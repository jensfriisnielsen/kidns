-- Device identity, naming, and the removal of login-time adoption.
--
-- A device is identified by its IP (already UNIQUE in 0001/0004). Its NAME is now
-- a separate, human-facing label: it defaults to the IP, is editable, and must be
-- globally unique case-insensitively (like a profile name).
--
-- `user_source_ips` existed only to feed the old "adopt the address you signed in
-- from" path, which is gone, so the table is dropped.

-- Give every device a name (older rows may predate the default).
UPDATE devices SET name = ip WHERE name = '';

-- Resolve any case-insensitive name collisions before the unique index goes on,
-- by suffixing every row but the lowest-id one in each collision group.
UPDATE devices
   SET name = name || '-' || id
 WHERE id NOT IN (SELECT MIN(id) FROM devices GROUP BY name COLLATE NOCASE);

CREATE UNIQUE INDEX IF NOT EXISTS devices_name_unique ON devices(name COLLATE NOCASE);

DROP TABLE IF EXISTS user_source_ips;
