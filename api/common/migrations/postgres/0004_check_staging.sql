-- Check-result staging (#402, sub-issue of #333): the scheduler writes each
-- answered result here in the same transaction as the outbox enqueue, and a
-- flush job loads rows into ClickHouse in one batched insert on a
-- configurable interval, deleting them only after ClickHouse acknowledges.
-- api/query reads not-yet-loaded rows from here (narrow SELECT role below)
-- and merges them into history/uptime answers. Decision S-3 amended.
--
-- Row identity is (tick_id, region): a retried pass re-stages the same rows
-- (tick ids are deterministic, scheduler.go), so staging is idempotent and a
-- flush retry after a crash cannot double-stage. The flush claims rows with
-- a lease (FOR UPDATE SKIP LOCKED), so concurrent flushers never send the
-- same row twice concurrently. Each claim records its owner: a flusher whose
-- lease lapsed can no longer release, delete, or aggregate rows a later
-- flusher owns. A crash between ClickHouse ack and the delete re-sends the
-- batch, and readers dedupe by (tick_id, region).
CREATE TABLE check_staging (
  id              bigserial PRIMARY KEY,
  org_id          uuid NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
  monitor_id      uuid NOT NULL REFERENCES monitors (id) ON DELETE CASCADE,
  tick_id         text NOT NULL,
  region          text NOT NULL,
  scheduled_at    timestamptz NOT NULL,
  checked_at      timestamptz NOT NULL,
  ok              boolean NOT NULL,
  cause           text NOT NULL DEFAULT '',
  status_code     integer NOT NULL DEFAULT 0,
  dns_ms          double precision NOT NULL DEFAULT 0,
  connect_ms      double precision NOT NULL DEFAULT 0,
  tls_ms          double precision NOT NULL DEFAULT 0,
  ttfb_ms         double precision NOT NULL DEFAULT 0,
  total_ms        double precision NOT NULL DEFAULT 0,
  cert_not_after  timestamptz,
  staged_at       timestamptz NOT NULL DEFAULT now(),
  leased_until    timestamptz,
  lease_owner     text,
  UNIQUE (tick_id, region)
);
CREATE INDEX check_staging_due ON check_staging (leased_until, staged_at);
CREATE INDEX check_staging_monitor ON check_staging (org_id, monitor_id, scheduled_at DESC);

ALTER TABLE check_staging ENABLE ROW LEVEL SECURITY;
ALTER TABLE check_staging FORCE ROW LEVEL SECURITY;
-- The bypass branch is restricted to the owning app role: a custom GUC is
-- session-settable by any role, so trusting 'on' alone would let the narrow
-- reader (or any stolen credential) read every org's staged rows (#402 review).
CREATE POLICY tenant ON check_staging USING (
  (current_user = 'upstat_app' AND current_setting('upstat.bypass', true) = 'on')
  OR org_id = nullif(current_setting('upstat.org_id', true), '')::uuid);

-- api/query's narrow reader (#402): SELECT on the staging table only, under
-- the same FORCE RLS tenant policy (the role is not the owner and has no
-- bypass). The role itself is provisioned out-of-band like upstat_app
-- (deploy/docker/postgres/init.sql for self-host; IaC + secrets manager in
-- cloud) — the app role running migrations cannot CREATE ROLE. This GRANT
-- therefore requires the role to exist; see deployment.md.
GRANT SELECT ON check_staging TO upstat_query;
