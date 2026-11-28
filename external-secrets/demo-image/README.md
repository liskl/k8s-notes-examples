# external-secrets-demo

Field Guide 10's demo image: one static binary, `/external-secrets-demo`, that shows what a Pod really
sees of a Secret, and never prints a value. Its one dependency is pgx v5, the PostgreSQL driver Field
Guide 07's demo uses.

A value is shown only as its length and its fingerprint: the first 8 hex digits of its SHA-256. Two
equal fingerprints mean the same value; a new fingerprint means the value changed. Check one by hand:

```bash
printf %s "$value" | sha256sum | cut -c1-8
kubectl get secret app-db-login -o jsonpath='{.data.password}' | base64 -d | sha256sum | cut -c1-8
```

A fingerprint of a short or guessable value can be guessed back from it. That is fine for a lab with
made-up values; it is not a thing to put in production logs.

Settings come from env vars, so a Deployment's `env:` block is the whole config. Times are UTC,
`HH:MM:SS`.

## watch

Reports env vars and mounted Secret files: once at start, then again whenever a file changes.

| Env var | Default | |
|---|---|---|
| `DEMO_ENV` | | comma list of env var names to report. Read once, at start: a process's env never changes |
| `DEMO_DIR` | | comma list of folders of mounted Secret files. Each file is a key; a folder inside (from `items:` with a path like `sub/x`) is read one level down |
| `DEMO_EVERY` | `2s` | how often the files are read |
| `DEMO_REREAD` | `true` | `false` reads the files once at start, like an app that never reads them again |
| `DEMO_ADDR` | `:8080` | where the table is served: `GET /` (the last table) and `GET /healthz` |

It reads a Secret volume the way the kubelet lays it out: the files sit in a hidden folder named for
the time, `..data` points at it, and each key is a link through `..data`. An update swaps `..data` in
one rename, so a read always gets the whole old file or the whole new one. Names starting `..` are
skipped. A `subPath` mount is a plain file that never changes; put its folder in `DEMO_DIR` to show it.

Across one change of a mounted Secret (the env var was set from the same Secret):

```
01:02:57 watch 1.0.0: env DB_USER,DB_PASS,NOPE (read once, at start); files in /creds (re-read every 2s); table on :8080
01:02:57 env  DB_USER         len=14  fp=975ca020 seen=01:02:57
01:02:57 env  DB_PASS         len=18  fp=9cecba4c seen=01:02:57
01:02:57 env  NOPE            unset
01:02:57 file /creds/password len=18  fp=9cecba4c seen=01:02:57
01:02:57 file /creds/username len=14  fp=975ca020 seen=01:02:57
01:03:01 changed file /creds/password: 9cecba4c -> 55825b6f
01:03:01 env  DB_USER         len=14  fp=975ca020 seen=01:02:57
01:03:01 env  DB_PASS         len=18  fp=9cecba4c seen=01:02:57
01:03:01 env  NOPE            unset
01:03:01 file /creds/password len=18  fp=55825b6f seen=01:03:01
01:03:01 file /creds/username len=14  fp=975ca020 seen=01:02:57
```

`seen` is when this process first saw that fingerprint for that key. A key that comes or goes prints
`added` or `removed`; a file it cannot read prints why (`permission denied`), never what is in it.
The same table, without the times in front, from inside the Pod or through a port:

```bash
kubectl exec deploy/watch -- /external-secrets-demo fingerprint /creds/password
kubectl port-forward deploy/watch 8080 & curl -s localhost:8080/
```

## db

The client for dynamic database logins. It holds ONE session open for as long as PostgreSQL lets it,
and every `DEMO_EVERY` also opens one NEW connection with the login as it reads it now, runs the
query, and closes it again. Each line says which of the two it was, who PostgreSQL says logged in
(`current_user`), for a new login when its role stops working (`rolvaliduntil`, `none` if never), and
`ok` with the query's answer, or `error` with the SQLSTATE and PostgreSQL's message.

| Env var | Default | |
|---|---|---|
| `PGHOST`, `PGPORT`, `PGDATABASE`, `PGSSLMODE`, ... | | libpq's own variables, which pgx reads |
| `DEMO_DB_USER_FILE`, `DEMO_DB_PASSWORD_FILE` | | the login from two files (a mounted Secret). Both or neither |
| `PGUSER`, `PGPASSWORD` | | the login from env (a Secret as env vars), when there are no files |
| `DEMO_REREAD` | `true` | `false` reads the files once at start |
| `DEMO_EVERY` | `5s` | time between lines |
| `DEMO_DB_QUERY` | `select count(*) from notes` | the query each line runs; its first column is printed, cut to 40 characters |

The user name is printed, since a page needs it and it is not a secret. The password never is. A held
session that PostgreSQL closes is opened again at the next line, with the login as it is then.

What happens when a role's grants are revoked and the role dropped, then a new login is written to
the files (PostgreSQL 17 in Docker on a laptop, with `DEMO_EVERY=2s`; some lines left out):

```
01:04:57 db 1.0.0: host=fg10-pg port=5432 db=app sslmode=disable; login from files /creds/username, /creds/password (re-read for every new connection); every 2s; query "select count(*) from notes"
01:04:57 session v-made-up-DBTE ok result=3
01:04:57 new     v-made-up-DBTE valid-until=01:06:56 ok result=3
01:05:01 session v-made-up-DBTE error 42501 permission denied for table notes
01:05:01 new     v-made-up-DBTE error 28P01 password authentication failed for user "v-made-up-DBTE"
01:05:05 session v-made-up-DBTE error 42501 permission denied for table notes
01:05:05 new     v-made-up-so2g valid-until=01:06:56 ok result=3
```

The held session lives on after its role is gone, but can do nothing. The new login works as soon as
the files hold the new one. With the login in env vars, every new line would keep failing: env never
changes.

## fingerprint

```
$ external-secrets-demo fingerprint /creds/password /creds/username
/creds/password len=18 fp=55825b6f
/creds/username len=14 fp=975ca020
```

`-` reads stdin. A file it cannot read prints why on stderr, and the exit code is 1.

## version

```
$ external-secrets-demo version
1.0.0
```

`-version` does the same.

## Test and build

The tests lay out real files the way the kubelet lays out a Secret volume, in the test's own
temporary folder, and swap `..data` as an update does. One test runs every command and fails if any
output, the web page included, holds any value it was given. `db` is tested as far as a real refused
connection goes (its config, its lines, and that a failed login prints no password); the live path
is proven on the lab.

```bash
docker run --rm -v "$PWD":/src -w /src -e GOTOOLCHAIN=local -e CGO_ENABLED=0 \
  docker.io/library/golang:1.27.4@sha256:5e8afd493a7124a8586e134d9b532731161d4b9becf9dee5a5956b107426f93d \
  sh -c 'go vet ./... && go test ./...'
docker build -t external-secrets-demo:dev .   # runs the same vet and tests first
```

The image is published by the workflow `external-secrets-demo-image` in this repository.
