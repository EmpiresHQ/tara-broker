package store

// schemaV1 is the whole schema of version 1, verbatim from
// docs/plan/contracts.md section 9.
const schemaV1 = `
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE services (
	name    TEXT PRIMARY KEY,
	enabled INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE principals (
	service    TEXT PRIMARY KEY,
	id         TEXT NOT NULL,
	name       TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE sessions (
	service         TEXT PRIMARY KEY,
	user_agent      TEXT NOT NULL,
	cookies         TEXT NOT NULL,           -- JSON array of store.Cookie
	expires_at      INTEGER NOT NULL,
	refreshed_at    INTEGER NOT NULL,
	unsettled_since INTEGER,                 -- NULL when not flagged
	created_at      INTEGER NOT NULL
);

CREATE TABLE actors (
	service      TEXT NOT NULL,
	principal_id TEXT NOT NULL,
	id           TEXT NOT NULL,
	name         TEXT NOT NULL,
	kind         TEXT NOT NULL,
	relation     TEXT NOT NULL,
	switchable   TEXT NOT NULL CHECK (switchable IN ('yes','no','unknown')),
	checked_at   INTEGER NOT NULL,
	PRIMARY KEY (service, principal_id, id)
);

CREATE TABLE tokens (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	label      TEXT NOT NULL UNIQUE,
	hash       BLOB NOT NULL UNIQUE,         -- SHA-256 of the token string
	created_at INTEGER NOT NULL,
	revoked_at INTEGER                       -- NULL while valid
);

CREATE TABLE grants (
	token_id     INTEGER NOT NULL REFERENCES tokens(id) ON DELETE CASCADE,
	service      TEXT NOT NULL,
	principal_id TEXT NOT NULL,
	actor_id     TEXT NOT NULL,
	PRIMARY KEY (token_id, service, principal_id, actor_id)
);

CREATE TABLE admin (
	id            INTEGER PRIMARY KEY CHECK (id = 1),
	password_hash TEXT NOT NULL,
	updated_at    INTEGER NOT NULL
);

CREATE TABLE audit (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	at              INTEGER NOT NULL,
	kind            TEXT NOT NULL CHECK (kind IN ('call','denied','admin')),
	agent           TEXT NOT NULL,           -- token label, or "admin", or "cli"
	service         TEXT NOT NULL DEFAULT '',
	tool            TEXT NOT NULL DEFAULT '',
	requested_actor TEXT NOT NULL DEFAULT '',
	verified_actor  TEXT NOT NULL DEFAULT '',
	outcome         TEXT NOT NULL,           -- 'pending', 'ok', 'interrupted' or a tara.Code
	finished_at     INTEGER
);
CREATE INDEX audit_at ON audit(at);
`

// schemaV2 adds the write flag to a grant, as the whole step from version 1
// to version 2.
const schemaV2 = `
ALTER TABLE grants ADD COLUMN write INTEGER NOT NULL DEFAULT 0 CHECK (write IN (0, 1));
`

// schemaV3 adds a grant's tool list, as the whole step from version 2 to
// version 3. A grant with limited = 1 is restricted to its rows in grant_tools.
const schemaV3 = `
CREATE TABLE grant_tools (
	token_id INTEGER NOT NULL, service TEXT NOT NULL, principal_id TEXT NOT NULL, actor_id TEXT NOT NULL,
	tool TEXT NOT NULL, write INTEGER NOT NULL DEFAULT 0 CHECK (write IN (0, 1)),
	PRIMARY KEY (token_id, service, principal_id, actor_id, tool),
	FOREIGN KEY (token_id, service, principal_id, actor_id) REFERENCES grants(token_id, service, principal_id, actor_id) ON DELETE CASCADE
);
ALTER TABLE grants ADD COLUMN limited INTEGER NOT NULL DEFAULT 0 CHECK (limited IN (0, 1));
`
