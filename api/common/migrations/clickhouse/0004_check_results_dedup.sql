-- Idempotent check_results (#402 audit B-2, sub-issue of #333): a flush
-- crash between the collector ack and the staging delete re-sends a batch,
-- and plain MergeTree kept those duplicates forever. check_results becomes a
-- ReplacingMergeTree keyed by (org_id, monitor_id, tick_id, region): a re-sent
-- row collapses with the original, latest-checked_at wins. Reads use FINAL
-- until merges catch up. The daily rollup must dedupe too: an insert-triggered
-- sum into AggregatingMergeTree cannot retract a re-send, so it becomes a
-- ReplacingMergeTree of one row per check and reads aggregate with FINAL.
-- Both histories are recomputed from the deduped rows.
--
-- Migration order matters: the MVs feeding the old tables are dropped
-- first (their triggers would copy into the renamed legacy tables), the
-- legacy tables are renamed aside, the new tables are created, history is
-- backfilled keeping the latest row per key, the rollups are recomputed,
-- and only then is the new MV created. Unlike the IF NOT EXISTS files, this
-- rebuild is one-way: a crash mid-migration is loud (the ledger is only
-- written on success) and leaves the original rows intact under the _legacy
-- names. To retry, drop the half-built check_results / check_uptime_daily
-- (and the two MVs if created) in the affected database, then restart — or
-- restore from the _legacy tables first if the backfill had started.

DROP VIEW IF EXISTS check_uptime_daily_mv;
DROP VIEW IF EXISTS check_results_mv;

RENAME TABLE check_uptime_daily TO check_uptime_daily_legacy;
RENAME TABLE check_results TO check_results_legacy;

CREATE TABLE check_results
(
    org_id LowCardinality(String),
    monitor_id String,
    tick_id String,
    region LowCardinality(String),
    scheduled_at DateTime64(3),
    checked_at DateTime64(3),
    ok UInt8,
    cause LowCardinality(String),
    status_code UInt16,
    dns_ms Float32,
    connect_ms Float32,
    tls_ms Float32,
    ttfb_ms Float32,
    total_ms Float32,
    cert_not_after Nullable(DateTime)
)
ENGINE = ReplacingMergeTree(checked_at)
PARTITION BY toYYYYMM(scheduled_at)
ORDER BY (org_id, monitor_id, tick_id, region)
TTL toDateTime(scheduled_at) + INTERVAL 90 DAY;

CREATE TABLE check_uptime_daily
(
    org_id LowCardinality(String),
    monitor_id String,
    day Date,
    tick_id String,
    region LowCardinality(String),
    checked_at DateTime64(3),
    ok UInt8,
    total_ms Float32
)
ENGINE = ReplacingMergeTree(checked_at)
PARTITION BY toYYYYMM(day)
ORDER BY (org_id, monitor_id, day, tick_id, region)
TTL day + INTERVAL 13 MONTH;

-- Backfill, latest checked_at per (tick_id, region) key wins.
INSERT INTO check_results SELECT * FROM check_results_legacy ORDER BY checked_at;

-- Recompute both histories from deduped rows only. The rollup keeps raw
-- check rows so a later re-send replaces rather than adds at read time.
INSERT INTO check_uptime_daily SELECT org_id, monitor_id, toDate(scheduled_at) AS day,
    tick_id, region, checked_at, ok, total_ms FROM check_results FINAL;

CREATE MATERIALIZED VIEW check_results_mv TO check_results AS
SELECT org_id,
    LogAttributes['monitor_id'] AS monitor_id,
    LogAttributes['tick_id'] AS tick_id,
    LogAttributes['region'] AS region,
    parseDateTime64BestEffortOrZero(LogAttributes['scheduled_at'], 3) AS scheduled_at,
    toDateTime64(Timestamp, 3) AS checked_at,
    LogAttributes['ok'] = 'true' AS ok,
    LogAttributes['cause'] AS cause,
    toUInt16OrZero(LogAttributes['status_code']) AS status_code,
    toFloat32OrZero(LogAttributes['dns_ms']) AS dns_ms,
    toFloat32OrZero(LogAttributes['connect_ms']) AS connect_ms,
    toFloat32OrZero(LogAttributes['tls_ms']) AS tls_ms,
    toFloat32OrZero(LogAttributes['ttfb_ms']) AS ttfb_ms,
    toFloat32OrZero(LogAttributes['total_ms']) AS total_ms,
    parseDateTimeBestEffortOrNull(LogAttributes['cert_not_after']) AS cert_not_after
FROM otel_logs
WHERE ServiceName = 'upstat.checks' AND LogAttributes['upstat.kind'] = 'check_result';

CREATE MATERIALIZED VIEW check_uptime_daily_mv TO check_uptime_daily AS
SELECT org_id, monitor_id, toDate(scheduled_at) AS day, tick_id, region, checked_at, ok, total_ms
FROM check_results;

DROP TABLE check_results_legacy;
DROP TABLE check_uptime_daily_legacy;
