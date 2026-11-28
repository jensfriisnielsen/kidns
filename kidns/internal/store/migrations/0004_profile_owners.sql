-- Profiles gain OWNERS, and a device may exist without a profile.
--
-- OWNERSHIP: a profile belongs to one or more people (its owners) and a person may
-- own several profiles - a person "has" exactly the set of profiles they own. One
-- of those is their DEFAULT: the profile a device starts on when it is adopted at
-- sign-in (`webui.adoptDevice`). Ownership is also the permission model: a
-- profile's owners may edit it, and any owner may clone any profile into one of
-- their own. Being an owner is independent of the `admin` role, which stays for
-- household-wide actions (the kill switch, other people's roles, device
-- add/delete).
--
-- NO PROFILE: `devices.profile_id` becomes nullable. A device with no profile of
-- its own follows its owner's default profile, then the service-wide default
-- profile (`GLUE_DEFAULT_PROFILE`), and is left unmapped in Technitium - and so
-- unfiltered - when neither exists.
--
-- Two tables are rebuilt here. SQLite cannot drop a column's NOT NULL or drop a
-- column at all, and `ALTER TABLE ... RENAME` rewrites OTHER tables' foreign-key
-- clauses, so each rebuild creates the replacement alongside, carries the data
-- over, drops the old table and renames the new one in. `users.profile_id` is
-- carried into `profile_owners` through a staging table because dropping the old
-- `users` table cascades into its children.

CREATE TABLE IF NOT EXISTS users_new (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL UNIQUE,
    role TEXT NOT NULL DEFAULT 'user' CHECK (role IN ('admin','user')),
    oidc_subject TEXT UNIQUE,
    password_hash TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

INSERT INTO users_new (id, username, role, oidc_subject, password_hash, created_at, updated_at)
    SELECT id, username, role, oidc_subject, password_hash, created_at, updated_at FROM users;

-- The old single-profile assignment, held outside any foreign key so it survives
-- the swap below.
CREATE TABLE users_profile_carry (
    user_id    INTEGER PRIMARY KEY,
    profile_id INTEGER NOT NULL
);
INSERT INTO users_profile_carry (user_id, profile_id)
    SELECT id, profile_id FROM users WHERE profile_id IS NOT NULL;

DROP TABLE users;
ALTER TABLE users_new RENAME TO users;

-- Who owns which profile, and which one is the owner's default. `users` has been
-- rebuilt by now, so the foreign key below binds to the new table.
CREATE TABLE profile_owners (
    profile_id INTEGER NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    is_default INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (profile_id, user_id)
);

-- At most one default profile per person.
CREATE UNIQUE INDEX profile_owners_default ON profile_owners (user_id) WHERE is_default = 1;

-- Every user's former single profile becomes an owned profile and their default.
INSERT INTO profile_owners (profile_id, user_id, is_default)
    SELECT profile_id, user_id, 1 FROM users_profile_carry;

DROP TABLE users_profile_carry;

-- A device's profile becomes optional (see the header). Rebuilt rather than
-- altered for the same reason as `users`.
ALTER TABLE devices RENAME TO devices_old;

CREATE TABLE devices (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    ip TEXT NOT NULL UNIQUE,
    mac TEXT NOT NULL DEFAULT '',
    profile_id INTEGER REFERENCES profiles(id) ON DELETE SET NULL,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    owner TEXT NOT NULL DEFAULT ''
);

INSERT INTO devices (id, name, ip, mac, profile_id, created_at, updated_at, owner)
    SELECT id, name, ip, mac, profile_id, created_at, updated_at, owner FROM devices_old;

DROP TABLE devices_old;
