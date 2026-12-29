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

// schemaV4 adds the shared person registry, the owner contact singleton, the
// care tables, dormant selectors and owner scope, as the whole step from
// version 3 to version 4.
const schemaV4 = `
CREATE TABLE known_identities (
    person_id INTEGER PRIMARY KEY AUTOINCREMENT,
    personal_code TEXT NOT NULL UNIQUE
        CHECK(length(personal_code)=11 AND personal_code NOT GLOB '*[^0-9]*'),
    name TEXT NOT NULL DEFAULT '',
    first_seen INTEGER NOT NULL,
    last_seen INTEGER NOT NULL CHECK(last_seen >= first_seen)
);
CREATE TABLE identity_sources (
    person_id INTEGER NOT NULL REFERENCES known_identities(person_id),
    service TEXT NOT NULL,
    role TEXT NOT NULL CHECK(role IN ('principal','represented')),
    name TEXT NOT NULL DEFAULT '',
    name_at INTEGER NOT NULL DEFAULT 0,
    first_seen INTEGER NOT NULL,
    last_seen INTEGER NOT NULL CHECK(last_seen >= first_seen),
    PRIMARY KEY (person_id,service,role)
);
CREATE TABLE owner_contact (
    id INTEGER PRIMARY KEY CHECK(id=1),
    mode TEXT NOT NULL DEFAULT 'auto' CHECK(mode IN ('auto','selected','cleared')),
    person_id INTEGER REFERENCES known_identities(person_id),
    manual_code TEXT NOT NULL DEFAULT '',
    phone TEXT NOT NULL DEFAULT '',
    hint_person_id INTEGER REFERENCES known_identities(person_id),
    phone_hint TEXT NOT NULL DEFAULT '',
    revision INTEGER NOT NULL DEFAULT 1 CHECK(revision > 0),
    CHECK((mode='selected' AND ((person_id IS NOT NULL AND manual_code='') OR
          (person_id IS NULL AND length(manual_code)=11 AND manual_code NOT GLOB '*[^0-9]*')))
          OR (mode<>'selected' AND person_id IS NULL AND manual_code='' AND phone='')),
    CHECK((hint_person_id IS NULL AND phone_hint='') OR
          (hint_person_id IS NOT NULL AND phone_hint<>'' AND mode<>'cleared'))
);
INSERT INTO owner_contact(id) VALUES(1);
CREATE TABLE care_assignments (
    assignment_id INTEGER PRIMARY KEY AUTOINCREMENT,
    person_id INTEGER NOT NULL REFERENCES known_identities(person_id),
    source TEXT NOT NULL,
    gp_code TEXT NOT NULL CHECK(gp_code <> ''),
    gp_name TEXT NOT NULL,
    gp_list TEXT NOT NULL,
    valid_from INTEGER NOT NULL,
    valid_to INTEGER,
    last_checked_at INTEGER NOT NULL,
    changed_at INTEGER,
    check_seq INTEGER NOT NULL DEFAULT 1,
    CHECK(last_checked_at >= valid_from),
    CHECK(valid_to IS NULL OR valid_to = last_checked_at)
);
CREATE UNIQUE INDEX one_current_gp ON care_assignments(person_id,source) WHERE valid_to IS NULL;
CREATE INDEX care_by_person ON care_assignments(person_id,source,assignment_id);
CREATE TABLE care_routes (
    route_id INTEGER PRIMARY KEY AUTOINCREMENT,
    assignment_id INTEGER NOT NULL REFERENCES care_assignments(assignment_id),
    practice_reg TEXT NOT NULL CHECK(length(practice_reg)=8 AND practice_reg NOT GLOB '*[^0-9]*'),
    practice_name TEXT NOT NULL,
    platform_code TEXT NOT NULL DEFAULT '',
    platform_name TEXT NOT NULL DEFAULT '',
    platform_host TEXT NOT NULL DEFAULT '',
    first_seen INTEGER NOT NULL,
    last_seen INTEGER NOT NULL CHECK(last_seen >= first_seen),
    stale_hint INTEGER NOT NULL DEFAULT 0 CHECK(stale_hint IN (0,1))
);
CREATE INDEX routes_by_assignment ON care_routes(assignment_id,route_id);
CREATE TABLE care_targets (
    route_id INTEGER NOT NULL REFERENCES care_routes(route_id),
    service TEXT NOT NULL,
    local_practice TEXT NOT NULL,
    local_gp TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (route_id,service)
);
CREATE TABLE grant_rules (
    rule_id INTEGER PRIMARY KEY,
    token_id INTEGER NOT NULL REFERENCES tokens(id) ON DELETE CASCADE,
    service TEXT NOT NULL,
    selector TEXT NOT NULL CHECK(selector IN ('self','person','all_represented')),
    person_id INTEGER REFERENCES known_identities(person_id),
    owner_id INTEGER REFERENCES known_identities(person_id),
    write INTEGER NOT NULL DEFAULT 0 CHECK(write IN (0,1)),
    limited INTEGER NOT NULL DEFAULT 0 CHECK(limited IN (0,1)),
    CHECK((selector='person') = (person_id IS NOT NULL))
);
CREATE UNIQUE INDEX one_grant_rule ON grant_rules(token_id,service,selector,coalesce(person_id,0));
CREATE TABLE grant_rule_tools (
    rule_id INTEGER NOT NULL REFERENCES grant_rules(rule_id) ON DELETE CASCADE,
    tool TEXT NOT NULL,
    write INTEGER NOT NULL DEFAULT 0 CHECK(write IN (0,1)),
    PRIMARY KEY (rule_id,tool)
);
CREATE TABLE grant_scope (
    service TEXT PRIMARY KEY,
    owner_id INTEGER NOT NULL REFERENCES known_identities(person_id),
    roster_ready INTEGER NOT NULL DEFAULT 0 CHECK(roster_ready IN (0,1))
);
CREATE TABLE owner_care (
    revision INTEGER PRIMARY KEY AUTOINCREMENT,
    person_id INTEGER NOT NULL REFERENCES known_identities(person_id),
    owner_id INTEGER NOT NULL REFERENCES known_identities(person_id),
    recorded_at INTEGER NOT NULL,
    gp_name TEXT NOT NULL DEFAULT '',
    practice_name TEXT NOT NULL DEFAULT '',
    platform_host TEXT NOT NULL DEFAULT '',
    cleared INTEGER NOT NULL DEFAULT 0 CHECK(cleared IN (0,1)),
    CHECK((cleared=1 AND gp_name='' AND practice_name='' AND platform_host='')
       OR (cleared=0 AND gp_name<>''))
);
CREATE INDEX owner_care_history ON owner_care(owner_id,person_id,revision);
CREATE TABLE practitioner_refusals (
    owner_id INTEGER NOT NULL REFERENCES known_identities(person_id),
    person_id INTEGER NOT NULL REFERENCES known_identities(person_id),
    refused_at INTEGER NOT NULL,
    PRIMARY KEY (owner_id,person_id)
);
`

// schemaV5 adds the token-level MayLogin opt-in, as the whole step from
// version 4 to version 5. Existing tokens default to off.
const schemaV5 = `
ALTER TABLE tokens ADD COLUMN may_login INTEGER NOT NULL DEFAULT 0 CHECK(may_login IN (0,1));
`

// schemaV6 adds the session's original authentication binding and anchor, as
// the whole step from version 5 to version 6. Existing rows stay null until the
// core infers a single historic route and the conservative anchor.
const schemaV6 = `
ALTER TABLE sessions ADD COLUMN binding TEXT;
ALTER TABLE sessions ADD COLUMN auth_at INTEGER;
`

// schemaV7 keeps the owner's favorites across disabling and re-enabling.
const schemaV7 = `
ALTER TABLE services ADD COLUMN favorite INTEGER NOT NULL DEFAULT 0 CHECK(favorite IN (0,1));
`

// schemaV8 adds the durable card reconnect state of a service: the enrolled
// owner key, the state (off, enrolled, eligible or suspended) and the fixed
// stop code while suspended.
const schemaV8 = `
ALTER TABLE services ADD COLUMN card_owner TEXT NOT NULL DEFAULT '';
ALTER TABLE services ADD COLUMN card_state TEXT NOT NULL DEFAULT 'off'
    CHECK(card_state IN ('off','enrolled','eligible','suspended'));
ALTER TABLE services ADD COLUMN card_stop TEXT NOT NULL DEFAULT '';
`

// schemaV9 stores the owner's booking e-mail on the singleton contact row, as
// the whole step from version 8 to version 9. Existing rows start with an empty
// e-mail.
const schemaV9 = `
ALTER TABLE owner_contact ADD COLUMN email TEXT NOT NULL DEFAULT '';
`

// schemaV10 stores the login landing secret with the session. Existing rows
// start with no value; the column is NULL when a portal declares none.
const schemaV10 = `
ALTER TABLE sessions ADD COLUMN landing_value TEXT;
`

// schemaV11 stores the portal origin bound to the landing secret. Existing
// rows start with no origin; it is NULL when the portal declares no landing.
const schemaV11 = `
ALTER TABLE sessions ADD COLUMN landing_origin TEXT;
`

// schemaV12 adds the per-portal ID card switch and the last fixed card login
// result. Existing rows start switched off with no recorded result.
const schemaV12 = `
ALTER TABLE services ADD COLUMN card_enabled INTEGER NOT NULL DEFAULT 0 CHECK(card_enabled IN (0,1));
ALTER TABLE services ADD COLUMN card_last_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE services ADD COLUMN card_last_result TEXT NOT NULL DEFAULT '';
`

// schemaV13 adds the password-wrapped data key, as the whole step from version
// 12 to version 13. The marker in meta says the key was initialized even when
// the wrapper row is gone. No existing row changes.
const schemaV13 = `
CREATE TABLE data_key (
	key_id     TEXT NOT NULL,
	iterations INTEGER NOT NULL,
	salt       BLOB NOT NULL,
	nonce      BLOB NOT NULL,
	wrapped    BLOB NOT NULL,
	id         INTEGER PRIMARY KEY CHECK (id = 1)
);
`

// schemaV14 stores the encrypted ID card PIN1 in one row, as the whole step
// from version 13 to version 14. The ciphertext uses the encrypted format and
// is registered in encryptedColumns; no existing row changes.
const schemaV14 = `
CREATE TABLE card_pin (
	id         INTEGER PRIMARY KEY CHECK (id = 1),
	ciphertext TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);
`

// schemaV15 adds the fixed action word to the audit row, as the whole step
// from version 14 to version 15. Existing rows start with no action word.
const schemaV15 = `
ALTER TABLE audit ADD COLUMN action TEXT NOT NULL DEFAULT '';
`

// schemaV16 starts the one-time session encryption takeover, as the whole
// step from version 15 to version 16. The marker starts pending; the first
// unlock encrypts the legacy plaintext columns and marks it done in one
// transaction.
const schemaV16 = `
INSERT INTO meta(key, value) VALUES('session_encryption', 'pending')
ON CONFLICT(key) DO NOTHING;
`
