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

const stagedColumns = `id, tick_id, monitor_id, org_id, region, scheduled_at, checked_at, ok, cause,
	status_code, dns_ms, connect_ms, tls_ms, ttfb_ms, total_ms, cert_not_after`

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
// flusher's lease lapses and its rows are claimed again.
func ClaimStaged(ctx context.Context, tx pgx.Tx, limit int, lease time.Duration) ([]StagedResult, error) {
	rows, err := tx.Query(ctx, `WITH due AS (
			SELECT id FROM check_staging
			WHERE leased_until IS NULL OR leased_until <= now()
			ORDER BY staged_at LIMIT $1 FOR UPDATE SKIP LOCKED)
		UPDATE check_staging s SET leased_until = now() + make_interval(secs => $2)
		FROM due WHERE s.id = due.id
		RETURNING `+stagedColumnsWithAlias("s"), limit, lease.Seconds())
	if err != nil {
		return nil, err
	}
	return collect(rows, scanStaged)
}

func stagedColumnsWithAlias(alias string) string {
	return alias + ".id, " + alias + ".tick_id, " + alias + ".monitor_id, " + alias + ".org_id, " + alias + ".region, " +
		alias + ".scheduled_at, " + alias + ".checked_at, " + alias + ".ok, " + alias + ".cause, " + alias + ".status_code, " +
		alias + ".dns_ms, " + alias + ".connect_ms, " + alias + ".tls_ms, " + alias + ".ttfb_ms, " + alias + ".total_ms, " +
		alias + ".cert_not_after"
}

// DeleteStaged removes flushed rows by id. It runs only after ClickHouse
// has acknowledged the batch, so a row is never deleted before it is loaded.
func DeleteStaged(ctx context.Context, tx pgx.Tx, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `DELETE FROM check_staging WHERE id = ANY($1)`, ids)
	return err
}

// ReleaseStaged ends a failed flush's leases so the next flush retries at once.
func ReleaseStaged(ctx context.Context, tx pgx.Tx, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE check_staging SET leased_until = NULL WHERE id = ANY($1)`, ids)
	return err
}
