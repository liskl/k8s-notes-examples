-- Field Guide 10, chapter 10: the shop's table, owned by the database's owner "shop", with three
-- made-up rows. Its rights go to the group role app_rw only: a login is useful exactly while it is
-- in app_rw.
SET ROLE shop;
CREATE TABLE notes (id serial PRIMARY KEY, body text NOT NULL, at timestamptz DEFAULT now());
INSERT INTO notes (body) VALUES ('made-up note 1'), ('made-up note 2'), ('made-up note 3');
GRANT SELECT, INSERT ON notes TO app_rw;
GRANT USAGE ON SEQUENCE notes_id_seq TO app_rw;
RESET ROLE;
