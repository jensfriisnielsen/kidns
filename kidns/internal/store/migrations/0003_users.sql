-- Users, their profile assignment, and the addresses they've been seen at.
--
-- The state document (internal/state) represents a user by username + role +
-- profile; `password_hash` (local, break-glass) and `oidc_subject` (Keycloak) are
-- deliberately internal and are NEVER exported to git.

CREATE TABLE IF NOT EXISTS users (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL UNIQUE,
    role TEXT NOT NULL DEFAULT 'user' CHECK (role IN ('admin','user')),
    profile_id INTEGER REFERENCES profiles(id) ON DELETE SET NULL,
    oidc_subject TEXT UNIQUE,
    password_hash TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

-- Sources a user has been seen at. RUNTIME ONLY - these churn constantly (phone
-- vs laptop, DHCP renewals) so they are never written to the state document.
CREATE TABLE IF NOT EXISTS user_source_ips (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    ip TEXT NOT NULL,
    first_seen TEXT NOT NULL,
    last_seen TEXT NOT NULL,
    PRIMARY KEY (user_id, ip)
);

-- A device can belong to a user, referenced by USERNAME so it round-trips
-- through the state document (which references users by name).
ALTER TABLE devices ADD COLUMN owner TEXT NOT NULL DEFAULT '';
