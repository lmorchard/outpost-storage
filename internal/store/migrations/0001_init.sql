-- 0001_init.sql — the v0 schema.
--
-- Item and member identifiers are stored as HMAC blinds (see internal/identity),
-- never as plain values. A dump of this database reveals no item, no person, and
-- no claim.

CREATE TABLE namespaces (
    name        TEXT PRIMARY KEY,
    preset      TEXT NOT NULL CHECK (preset IN (
                    'private-to-user',
                    'group-hidden-from-owner',
                    'public-read',
                    'collect'
                )),
    schema_json TEXT NOT NULL,
    blind_to    TEXT NOT NULL DEFAULT '[]',
    exclusive   INTEGER NOT NULL DEFAULT 0 CHECK (exclusive IN (0, 1)),
    created_at  TEXT NOT NULL
);

CREATE TABLE members (
    id               TEXT PRIMARY KEY,
    namespace        TEXT NOT NULL REFERENCES namespaces(name) ON DELETE CASCADE,
    display_name     TEXT NOT NULL,
    credential_state TEXT NOT NULL DEFAULT 'bearer'
                     CHECK (credential_state IN ('bearer', 'passkey')),
    created_at       TEXT NOT NULL
);

CREATE INDEX members_namespace ON members(namespace);

-- An invite is never consumed: last_used_at is operator convenience and
-- revoked_at is the kill switch. There is deliberately no redeemed_at.
CREATE TABLE invites (
    invite_id    TEXT PRIMARY KEY,
    namespace    TEXT NOT NULL REFERENCES namespaces(name) ON DELETE CASCADE,
    member_id    TEXT NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    secret_hash  TEXT NOT NULL UNIQUE,
    code_hash    TEXT,
    label        TEXT,
    created_at   TEXT NOT NULL,
    last_used_at TEXT,
    revoked_at   TEXT
);

CREATE INDEX invites_namespace ON invites(namespace);

CREATE TABLE tokens (
    token_hash   TEXT PRIMARY KEY,
    invite_id    TEXT NOT NULL REFERENCES invites(invite_id) ON DELETE CASCADE,
    created_at   TEXT NOT NULL,
    last_used_at TEXT,
    revoked_at   TEXT
);

CREATE INDEX tokens_invite ON tokens(invite_id);

-- One value per (namespace, item, member).
--
-- Exclusivity across members is enforced in the write path rather than by an
-- index: SQLite cannot express a partial unique index whose condition depends on
-- another table's column, and namespaces.exclusive is exactly that. Writes take
-- BEGIN IMMEDIATE, which serializes them, so a check-then-insert is atomic.
CREATE TABLE records (
    namespace   TEXT NOT NULL REFERENCES namespaces(name) ON DELETE CASCADE,
    item_hash   TEXT NOT NULL,
    member_hash TEXT NOT NULL,
    value_json  TEXT NOT NULL,
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL,
    UNIQUE (namespace, item_hash, member_hash)
);

CREATE INDEX records_lookup ON records(namespace, item_hash);
