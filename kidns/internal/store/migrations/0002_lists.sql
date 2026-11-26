-- Named allowlist definitions + per-profile assignment, mirroring the
-- blocklist_catalog / profile_blocklists pair so the git-synced state document
-- can represent both list kinds symmetrically.
--
-- The `items` column on both catalogs holds the full definition as a JSON array
-- of entries (URLs and/or literal domains). The legacy `url` column keeps the
-- primary URL so existing callers (and the scheduler) keep working unchanged.
--
-- Enforcement note: Technitium's Advanced Blocking app has no allow-list-URL
-- field, so allowlists are expanded into literal `allowed` domains by the
-- scheduler in a later phase; this migration only adds storage + sync fidelity.
ALTER TABLE blocklist_catalog ADD COLUMN items TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS allowlist_catalog (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    key TEXT NOT NULL UNIQUE,
    label TEXT NOT NULL,
    category TEXT NOT NULL DEFAULT '',
    url TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL DEFAULT 'hosts',
    items TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS profile_allowlists (
    profile_id INTEGER NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    allowlist_id INTEGER NOT NULL REFERENCES allowlist_catalog(id) ON DELETE CASCADE,
    PRIMARY KEY (profile_id, allowlist_id)
);
