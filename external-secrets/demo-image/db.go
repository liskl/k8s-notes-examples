package main

// db is the client for the dynamic database logins: what an app sees when the login it was given dies.
//
// It holds ONE session open for as long as it can, and every DEMO_EVERY it also opens one NEW
// connection with the login as it reads it now. Each line says which of the two it was, who PostgreSQL
// says logged in (current_user), and whether the query worked:
//
//	10:12:16 session v-kubernet-app-DBTE ok result=3
//	10:12:16 new     v-kubernet-app-DBTE valid-until=10:14:10 ok result=3
//	10:14:11 session v-kubernet-app-DBTE error 42501 permission denied for table notes
//	10:14:11 new     v-kubernet-app-DBTE error 28P01 password authentication failed for user "v-kubernet-app-DBTE..."
//
// The first error is the held session after OpenBao revoked its role's grants: the session lives, its
// rights do not. The second is a new login with a password whose role is gone. The login comes from two
// files (DEMO_DB_USER_FILE and DEMO_DB_PASSWORD_FILE, a mounted Secret) or from PGUSER and PGPASSWORD (a
// Secret as env vars). With DEMO_REREAD=true (the default) the files are read again for every new
// connection; env vars never change in a running process, whatever happens to the Secret.
//
// Everything else comes from libpq's env vars (PGHOST, PGPORT, PGDATABASE, PGSSLMODE, ...), which pgx
// reads. The user name is printed, since the page needs it and it is not a secret; the password never is.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

type dbConfig struct {
	userFile, passwordFile string        // DEMO_DB_USER_FILE, DEMO_DB_PASSWORD_FILE; both or neither
	reread                 bool          // DEMO_REREAD: false reads the files once, at start
	every                  time.Duration // DEMO_EVERY
	query                  string        // DEMO_DB_QUERY
}

func parseDB(getenv env) (dbConfig, error) {
	c := dbConfig{userFile: getenv.get("DEMO_DB_USER_FILE"), passwordFile: getenv.get("DEMO_DB_PASSWORD_FILE"),
		query: getenv.get("DEMO_DB_QUERY")}
	if c.query == "" {
		c.query = "select count(*) from notes"
	}
	var err error
	if c.every, err = every(getenv, "DEMO_EVERY", 5*time.Second); err != nil {
		return c, err
	}
	if c.reread, err = reread(getenv); err != nil {
		return c, err
	}
	if (c.userFile == "") != (c.passwordFile == "") {
		return c, errors.New("DEMO_DB_USER_FILE and DEMO_DB_PASSWORD_FILE go together")
	}
	return c, nil
}

// fromFiles says whether the login is read from files; if not, pgx takes PGUSER and PGPASSWORD.
func (c dbConfig) fromFiles() bool { return c.userFile != "" }

// describe is the first line db prints: where it connects and where its login comes from. No password.
func (c dbConfig) describe(getenv env) string {
	login := "env PGUSER, PGPASSWORD (read once: env never changes)"
	if c.fromFiles() {
		when := "re-read for every new connection"
		if !c.reread {
			when = "read once, at start"
		}
		login = fmt.Sprintf("files %s, %s (%s)", c.userFile, c.passwordFile, when)
	}
	return fmt.Sprintf("db %s: host=%s port=%s db=%s sslmode=%s; login from %s; every %s; query %q",
		version, getenv.get("PGHOST"), getenv.get("PGPORT"), getenv.get("PGDATABASE"), getenv.get("PGSSLMODE"),
		login, c.every, c.query)
}

type login struct{ user, password string }

// readLogin reads the two files. A Secret's file holds the value as it is; a trailing newline (from a
// file written by hand) is dropped.
func readLogin(c dbConfig) (login, error) {
	u, err := os.ReadFile(c.userFile)
	if err != nil {
		return login{}, err
	}
	p, err := os.ReadFile(c.passwordFile)
	if err != nil {
		return login{}, err
	}
	return login{user: strings.TrimRight(string(u), "\r\n"), password: strings.TrimRight(string(p), "\r\n")}, nil
}

// line is one line of db's output. kind is "session" or "new"; for a new login, validUntil is when its
// role stops working (rolvaliduntil), "none" if never, "" to leave it out.
func line(t time.Time, kind, user, validUntil, result string, err error) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %-7s %s", clock(t), kind, user)
	if validUntil != "" {
		fmt.Fprintf(&b, " valid-until=%s", validUntil)
	}
	if err != nil {
		fmt.Fprintf(&b, " error %s", short(err))
	} else {
		fmt.Fprintf(&b, " ok result=%s", result)
	}
	return b.String()
}

// short makes an error one line: a PostgreSQL error as its SQLSTATE and message, a failed connection as
// the reason only (pgx starts it with "failed to connect to `user=... database=...`:"), anything else
// as it is; cut to 100 characters.
func short(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return cut(fmt.Sprintf("%s %s", pe.Code, pe.Message), 100)
	}
	s := err.Error()
	var ce *pgconn.ConnectError
	if errors.As(err, &ce) {
		if inner := errors.Unwrap(ce); inner != nil {
			s = "connect: " + inner.Error()
		}
	}
	return cut(strings.ReplaceAll(s, "\n", " "), 100)
}

func cut(s string, n int) string {
	if len(s) > n {
		return s[:n-3] + "..."
	}
	return s
}

// validUntil formats a role's rolvaliduntil.
func validUntil(t pgtype.Timestamptz) string {
	switch {
	case !t.Valid:
		return "none"
	case t.InfinityModifier == pgtype.Infinity:
		return "infinity"
	case t.InfinityModifier == pgtype.NegativeInfinity:
		return "-infinity"
	}
	return clock(t.Time)
}

type dbClient struct {
	cfg   dbConfig
	fixed login // the login read at start, when the files are read once
}

// connect opens one connection with libpq's env vars and the login as it is now.
func (d *dbClient) connect(ctx context.Context) (*pgx.Conn, string, error) {
	cfg, err := pgx.ParseConfig("")
	if err != nil {
		return nil, "", err
	}
	if d.cfg.fromFiles() {
		l := d.fixed
		if d.cfg.reread {
			if l, err = readLogin(d.cfg); err != nil {
				return nil, "?", err
			}
		}
		cfg.User, cfg.Password = l.user, l.password
	}
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(c, cfg)
	return conn, cfg.User, err
}

// ask runs the query, then asks current_user and (for a new login) the role's valid-until, and makes
// the line. The query goes first: after OpenBao drops a role, the session that still holds it fails
// every statement, and the query's own error ("permission denied for table notes") says the most;
// current_user would only say "invalid role OID". user is who it logged in as, for when current_user
// cannot be had.
func (d *dbClient) ask(ctx context.Context, conn *pgx.Conn, kind, user string, withValidUntil bool) string {
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	now := time.Now()
	var v any
	err := conn.QueryRow(c, d.cfg.query).Scan(&v)
	var who string
	if conn.QueryRow(c, "select current_user").Scan(&who) == nil {
		user = who
	}
	until := ""
	if withValidUntil {
		var t pgtype.Timestamptz
		until = "?"
		if conn.QueryRow(c, "select rolvaliduntil from pg_roles where rolname = current_user").Scan(&t) == nil {
			until = validUntil(t)
		}
	}
	if err != nil {
		return line(now, kind, user, until, "", err)
	}
	return line(now, kind, user, until, cut(fmt.Sprint(v), 40), nil)
}

func dbCmd(ctx context.Context, getenv env, stdout, stderr io.Writer) int {
	cfg, err := parseDB(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "db: %v\n", err)
		return 2
	}
	d := &dbClient{cfg: cfg}
	if cfg.fromFiles() && !cfg.reread {
		if d.fixed, err = readLogin(cfg); err != nil {
			fmt.Fprintf(stderr, "db: %s\n", reason(err))
			return 1
		}
	}
	out := log.New(stdout, "", 0)
	out.Printf("%s %s", clock(time.Now()), cfg.describe(getenv))

	var session *pgx.Conn
	var sessionUser string
	defer func() {
		if session != nil {
			session.Close(context.Background())
		}
	}()
	tick := time.NewTicker(cfg.every)
	defer tick.Stop()
	for {
		// The held session: opened once, and opened again only if PostgreSQL closed it.
		if session == nil || session.IsClosed() {
			conn, user, err := d.connect(ctx)
			if err != nil {
				out.Print(line(time.Now(), "session", user, "", "", err))
			} else {
				session, sessionUser = conn, user
				out.Print(d.ask(ctx, session, "session", sessionUser, false))
			}
		} else {
			out.Print(d.ask(ctx, session, "session", sessionUser, false))
		}
		// A new login, closed again at once.
		conn, user, err := d.connect(ctx)
		if err != nil {
			out.Print(line(time.Now(), "new", user, "", "", err))
		} else {
			out.Print(d.ask(ctx, conn, "new", user, true))
			conn.Close(context.Background())
		}
		select {
		case <-ctx.Done():
			return 0
		case <-tick.C:
		}
	}
}
