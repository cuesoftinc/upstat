-- Last-good public status bars in Postgres (#406, sub-issue of #333).
--
-- Before this, the public status page kept its 90-day bars in a 5-minute
-- in-process cache backed by api/query, so a cold instance (or an
-- unreachable ClickHouse) showed empty bars and every anonymous visit
-- after a cache miss woke ClickHouse for up to 3 s. Now each flush
-- recomputes every touched monitor's strips from Postgres alone
-- (check_agg_minute plus not-yet-flushed staged rows) and upserts one
-- snapshot row per monitor here, in the same transaction that deletes
-- the flushed staging rows. The public page reads these rows and never
-- calls ClickHouse in steady state; a snapshot is seeded from
-- api/query only while no snapshot row exists for a
-- monitor (the pre-#406 history gap), and from then on Postgres is the
-- source of truth for bars.
--
-- ok_total_ms keeps passing latencies per minute bucket so the 24-hour
-- p95 on the status page is computable without ClickHouse, the same
-- nearest-rank union api/query already merges from staged rows.
-- Buckets are one scheduler tick, so the array stays tiny.
ALTER TABLE check_agg_minute ADD COLUMN ok_total_ms double precision[] NOT NULL DEFAULT '{}';

CREATE TABLE status_bar_snapshot (
  org_id       uuid NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
  monitor_id   uuid NOT NULL REFERENCES monitors (id) ON DELETE CASCADE,
  days         integer NOT NULL,
  payload      jsonb NOT NULL,
  computed_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, monitor_id)
);

ALTER TABLE status_bar_snapshot ENABLE ROW LEVEL SECURITY;
ALTER TABLE status_bar_snapshot FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant ON status_bar_snapshot USING (
  (current_user = 'upstat_app' AND current_setting('upstat.bypass', true) = 'on')
  OR org_id = nullif(current_setting('upstat.org_id', true), '')::uuid);
