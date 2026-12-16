-- Runs once, on an empty data directory. api/common connects as
-- upstat_app: a non-superuser that owns its database, so FORCE row-level
-- security applies to it (S-9). Superusers bypass RLS entirely.
CREATE ROLE upstat_app LOGIN PASSWORD 'upstat_app' NOSUPERUSER NOBYPASSRLS;
-- api/query's narrow staged-reads role (#402): SELECT on check_staging only
-- (granted by migration 0004), FORCE RLS applies. Local dev password only;
-- cloud provisions its own via the secrets manager.
CREATE ROLE upstat_query LOGIN PASSWORD 'upstat_query' NOSUPERUSER NOBYPASSRLS;
CREATE DATABASE upstat OWNER upstat_app;
