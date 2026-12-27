-- Read by sqlc only. The gateway creates the schema before migrating; a migration must
-- not, because CREATE SCHEMA needs CREATE on the database even when the schema exists.
CREATE SCHEMA write_runs;
