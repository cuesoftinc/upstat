package repository

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// ── Check-result staging (#402) ─────────────────────────────────────────
//
// The scheduler stages each answered region result here in the same
// transaction as the outbox enqueue, so a result is never dispatched without
// being staged. A flush claims due rows under a lease, sends them to
// ClickHouse in one batched insert, and deletes them only after the ack:
// a crash anywhere before the delete leaves the rows staged for the next
// flush (at-least-once). (tick_id, region) is unique, so a retried pass
// re-stages idempotently and a re-sent batch dedupes on read.

// StagedResult is one row of check_staging, mirroring service.CheckResult
// plus the staging row id the flush needs to delete by.
type StagedResult struct {
	ID           int64
	TickID       string
	MonitorID    string
	OrgID        string
	Region       string
	ScheduledAt  time.Time
	CheckedAt    time.Time
	OK           bool
	Cause        string
	StatusCode   int
	DNSMs        float64
	ConnectMs    float64
	TLSMs        float64
	TTFBms       float64
	TotalMs      float64
	CertNotAfter *time.Time
}

func scanStaged(r pgx.Row) (*StagedResult, error) {
	var s StagedResult
	return &s, r.Scan(&s.ID, &s.TickID, &s.MonitorID, &s.OrgID, &s.Region, &s.ScheduledAt, &s.CheckedAt, &s.OK, &s.Cause,
		&s.StatusCode, &s.DNSMs, &s.ConnectMs, &s.TLSMs, &s.TTFBms, &s.TotalMs, &s.CertNotAfter)
}

// StageResults inserts answered results, ignoring rows already staged
// (a retried pass re-stages the same deterministic ticks). One statement,
// so the batch is atomic with the rest of the pass transaction.
func StageResults(ctx context.Context, tx pgx.Tx, rows []StagedResult) error {
	if len(rows) == 0 {
		return nil
	}
	orgs, monitors, ticks, regions := make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows))
	scheduled, checked := make([]time.Time, len(rows)), make([]time.Time, len(rows))
	oks, causes, codes := make([]bool, len(rows)), make([]string, len(rows)), make([]int32, len(rows))
	dns, connect, tls, ttfb, total := make([]float64, len(rows)), make([]float64, len(rows)), make([]float64, len(rows)), make([]float64, len(rows)), make([]float64, len(rows))
	certs := make([]*time.Time, len(rows))
	for i, r := range rows {
		orgs[i], monitors[i], ticks[i], regions[i] = r.OrgID, r.MonitorID, r.TickID, r.Region
		scheduled[i], checked[i], oks[i], causes[i], codes[i] = r.ScheduledAt, r.CheckedAt, r.OK, r.Cause, int32(r.StatusCode)
		dns[i], connect[i], tls[i], ttfb[i], total[i] = r.DNSMs, r.ConnectMs, r.TLSMs, r.TTFBms, r.TotalMs
		certs[i] = r.CertNotAfter
	}
	_, err := tx.Exec(ctx, `INSERT INTO check_staging (org_id, monitor_id, tick_id, region, scheduled_at, checked_at, ok, cause,
			status_code, dns_ms, connect_ms, tls_ms, ttfb_ms, total_ms, cert_not_after)
		SELECT * FROM unnest($1::uuid[], $2::uuid[], $3::text[], $4::text[], $5::timestamptz[], $6::timestamptz[], $7::boolean[],
			$8::text[], $9::integer[], $10::double precision[], $11::double precision[], $12::double precision[],
			$13::double precision[], $14::double precision[], $15::timestamptz[])
		ON CONFLICT (tick_id, region) DO NOTHING`,
		orgs, monitors, ticks, regions, scheduled, checked, oks, causes, codes, dns, connect, tls, ttfb, total, certs)
	return err
}

// ClaimStaged leases up to limit due staged rows for one flush. SKIP LOCKED
// plus the lease mean concurrent flushers take disjoint batches; a crashed
// flusher's lease lapses and its rows are claimed again. The owner token
// fences a stale flusher from finalizing rows another flusher now owns.
func ClaimStaged(ctx context.Context, tx pgx.Tx, limit int, lease time.Duration, owner string) ([]StagedResult, error) {
	rows, err := tx.Query(ctx, `WITH due AS (
			SELECT id FROM check_staging
			WHERE leased_until IS NULL OR leased_until <= now()
			ORDER BY staged_at LIMIT $1 FOR UPDATE SKIP LOCKED)
		UPDATE check_staging s SET leased_until = now() + make_interval(secs => $2), lease_owner = $3
		FROM due WHERE s.id = due.id
		RETURNING `+stagedColumnsWithAlias("s"), limit, lease.Seconds(), owner)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanStaged)
}

func stagedColumnsWithAlias(alias string) string {
	p := ""
	if alias != "" {
		p = alias + "."
	}
	return p + "id, " + p + "tick_id, " + p + "monitor_id, " + p + "org_id, " + p + "region, " +
		p + "scheduled_at, " + p + "checked_at, " + p + "ok, " + p + "cause, " + p + "status_code, " +
		p + "dns_ms, " + p + "connect_ms, " + p + "tls_ms, " + p + "ttfb_ms, " + p + "total_ms, " +
		p + "cert_not_after"
}

// DeleteStaged removes flushed rows the caller still owns and returns them.
// It runs only after ClickHouse has acknowledged the batch, so a row is never
// deleted before it is loaded; if another flusher took over a lapsed lease,
// no row is returned and the caller aggregates nothing.
func DeleteStaged(ctx context.Context, tx pgx.Tx, ids []int64, owner string) ([]StagedResult, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `DELETE FROM check_staging
		WHERE id = ANY($1) AND lease_owner = $2
		RETURNING `+stagedColumnsWithAlias(""), ids, owner)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanStaged)
}

// ReleaseStaged ends a failed flush's leases so the next flush retries at once.
// Rows another flusher has claimed since are left alone.
func ReleaseStaged(ctx context.Context, tx pgx.Tx, ids []int64, owner string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE check_staging SET leased_until = NULL, lease_owner = NULL
		WHERE id = ANY($1) AND lease_owner = $2`, ids, owner)
	return err
}

// StagedCounts folds not-yet-loaded rows into the check SLI inside Postgres
// (#404 S-R4). Aggregating here rather than loading rows into Go removes the
// old 100k cap: with CHECK_FLUSH_INTERVAL=0 or a failing collector, a long
// backlog can no longer silently undercount a 30-day SLI.
func StagedCounts(ctx context.Context, tx pgx.Tx, orgID, monitorID string, from, to time.Time) (checks, passing int64, err error) {
	err = tx.QueryRow(ctx, `SELECT count(*), coalesce(count(*) FILTER (WHERE ok), 0)
		FROM check_staging WHERE org_id = $1 AND monitor_id = $2
		AND scheduled_at >= $3 AND scheduled_at < $4`, orgID, monitorID, from.UTC(), to.UTC()).Scan(&checks, &passing)
	return checks, passing, err
}

// RecordFlushAggregates folds the rows a flush actually deleted into minute
// aggregates and stamps each owning org's checks watermark, inside the same
// transaction as the delete (#404). Rows returned by DeleteStaged are owned
// by the caller, so a flusher whose lease was taken over cannot aggregate a
// second copy. A crash after the ack but before the delete can still re-send
// the batch and count it twice here: ClickHouse dedups by (tick_id, region),
// but Postgres aggregates have no tick identity. Bounded to the ack/delete
// race window; see record D2.
func RecordFlushAggregates(ctx context.Context, tx pgx.Tx, rows []StagedResult) error {
	if len(rows) == 0 {
		return nil
	}
	type aggKey struct {
		org, monitor string
		bucket       time.Time
	}
	type aggRow struct {
		checks, passing int64
		okTotalMs       []float64
	}
	aggs := map[aggKey]*aggRow{}
	maxChecked := map[string]time.Time{}
	for _, r := range rows {
		if r.CheckedAt.After(maxChecked[r.OrgID]) {
			maxChecked[r.OrgID] = r.CheckedAt
		}
		k := aggKey{r.OrgID, r.MonitorID, r.ScheduledAt.UTC().Truncate(time.Minute)}
		a := aggs[k]
		if a == nil {
			// Non-nil from the start: pgx encodes a nil slice as SQL
			// NULL, but ok_total_ms is NOT NULL (all-failed buckets
			// have no passing latencies yet must still fold).
			a = &aggRow{okTotalMs: []float64{}}
			aggs[k] = a
		}
		a.checks++
		if r.OK {
			a.passing++
			a.okTotalMs = append(a.okTotalMs, r.TotalMs)
		}
	}
	for k, a := range aggs {
		if _, err := tx.Exec(ctx, `INSERT INTO check_agg_minute (org_id, monitor_id, bucket, checks, passing, ok_total_ms)
			VALUES ($1,$2,$3,$4,$5,$6)
			ON CONFLICT (org_id, monitor_id, bucket) DO UPDATE SET
				checks = check_agg_minute.checks + EXCLUDED.checks,
				passing = check_agg_minute.passing + EXCLUDED.passing,
				ok_total_ms = check_agg_minute.ok_total_ms || EXCLUDED.ok_total_ms`,
			k.org, k.monitor, k.bucket, a.checks, a.passing, a.okTotalMs); err != nil {
			return err
		}
	}
	for org, checked := range maxChecked {
		if _, err := tx.Exec(ctx, `INSERT INTO ingest_watermark (org_id, signal, seen_at) VALUES ($1,'checks',$2)
			ON CONFLICT (org_id, signal) DO UPDATE SET seen_at = GREATEST(ingest_watermark.seen_at, EXCLUDED.seen_at)`,
			org, checked); err != nil {
			return err
		}
	}
	return nil
}

// StampWatermark records that telemetry of one signal was ingested for an
// org at `at` (observability's accepted-OTLP path, #404). Missing rows are created;
// existing watermarks only move forward.
func StampWatermark(ctx context.Context, tx pgx.Tx, orgID, signal string, at time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO ingest_watermark (org_id, signal, seen_at) VALUES ($1,$2,$3)
		ON CONFLICT (org_id, signal) DO UPDATE SET seen_at = GREATEST(ingest_watermark.seen_at, EXCLUDED.seen_at)`,
		orgID, signal, at)
	return err
}

// Watermarks returns one org's ingest watermarks by signal.
func Watermarks(ctx context.Context, tx pgx.Tx, orgID string) (map[string]time.Time, error) {
	rows, err := tx.Query(ctx, `SELECT signal, seen_at FROM ingest_watermark WHERE org_id = $1`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var signal string
		var at time.Time
		if err := rows.Scan(&signal, &at); err != nil {
			return nil, err
		}
		out[signal] = at
	}
	return out, rows.Err()
}

// CheckCounts sums minute aggregates for one monitor over [from, to).
// Minute buckets match the scheduler's tick, so a partially covered edge
// minute misstates the window by at most one tick (#404 review B-1).
func CheckCounts(ctx context.Context, tx pgx.Tx, orgID, monitorID string, from, to time.Time) (checks, passing int64, err error) {
	err = tx.QueryRow(ctx, `SELECT coalesce(sum(checks),0), coalesce(sum(passing),0) FROM check_agg_minute
		WHERE org_id = $1 AND monitor_id = $2 AND bucket >= $3 AND bucket < $4`, orgID, monitorID, from.UTC(), to.UTC()).Scan(&checks, &passing)
	return checks, passing, err
}

// PruneCheckAggregates deletes buckets older than the retention (90 days,
// matching check_results TTL) so SLI windows stay bounded (#404).
func PruneCheckAggregates(ctx context.Context, tx pgx.Tx, olderThan time.Duration) (int64, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM check_agg_minute WHERE bucket < now() - make_interval(secs => $1)`, olderThan.Seconds())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
