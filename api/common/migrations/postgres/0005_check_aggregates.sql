-- Postgres check aggregates + ingest watermarks (#404, sub-issue of #333).
--
-- check_agg_minute: per (org, monitor, minute) completed/passing counts,
-- written by api/common inside each #402 flush transaction (same tx that
-- deletes the flushed staging rows), so check-based SLO SLIs are computed
-- from Postgres + staged rows with zero ClickHouse calls. Minute buckets
-- match the scheduler's 60 s tick, so both the 30-day SLI and the 1-hour
-- burn window have <= 1 minute of bucket-boundary skew (review B-1); older
-- buckets are pruned by the retention job (90 days matches check_results TTL).
--
-- ingest_watermark: last-seen timestamp per (org, signal) where signal in
-- ('checks','logs','traces','metrics'). 'checks' is stamped by the flush;
-- OTLP signals are stamped by api/observability through api/common's
-- token-guarded internal endpoint after a successful forward. A missing
-- watermark still means "unknown — query" (fail-open), e.g. when the
-- observability→common call is unconfigured or failing.
CREATE TABLE check_agg_minute (
  org_id       uuid NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
  monitor_id   uuid NOT NULL REFERENCES monitors (id) ON DELETE CASCADE,
  bucket       timestamptz NOT NULL,
  checks       bigint NOT NULL DEFAULT 0,
  passing      bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (org_id, monitor_id, bucket)
);
CREATE INDEX check_agg_minute_org ON check_agg_minute (org_id, bucket);

CREATE TABLE ingest_watermark (
  org_id     uuid NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
  signal     text NOT NULL CHECK (signal IN ('checks', 'logs', 'traces', 'metrics')),
  seen_at    timestamptz NOT NULL,
  PRIMARY KEY (org_id, signal)
);

DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['check_agg_minute', 'ingest_watermark']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant ON %I USING (
      (current_user = 'upstat_app' AND current_setting('upstat.bypass', true) = 'on')
      OR org_id = nullif(current_setting('upstat.org_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;

-- api/query's narrow reader extends to the aggregates it already overlays
-- (#402 role): checks SLI reads need the buckets too. Watermarks are
-- read by analytics through api/common's internal endpoint, not by query.
GRANT SELECT ON check_agg_minute TO upstat_query;
