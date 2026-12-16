package telemetry

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// StagedReader reads not-yet-flushed check results from Postgres (#402).
// The production implementation is narrow: a read-only role with SELECT on
// check_staging and check_agg_minute only, scoped per request by the FORCE
// RLS tenant policy.
// A nil Staged on Service disables the overlay (ClickHouse-only answers).
type StagedReader interface {
	Recent(ctx context.Context, orgID, monitorID string, since time.Time, limit int) ([]StagedRow, error)
	Days(ctx context.Context, orgID string, monitorIDs []string, first time.Time) ([]StagedDay, error)
}

// StagedRow mirrors one check_staging row the overlay needs.
type StagedRow struct {
	TickID      string
	MonitorID   string
	Region      string
	ScheduledAt time.Time
	CheckedAt   time.Time
	OK          bool
	StatusCode  int
	TotalMs     float64
	Cause       string
}

// StagedDay is one monitor-day tally from staged rows.
type StagedDay struct {
	MonitorID string
	Day       string // YYYY-MM-DD (UTC)
	Checks    int
	Passing   int
	OKTotalMs []float64 // total_ms of passing rows, for p95
}

// pgStaged is the Postgres-backed StagedReader. Every call runs in a
// transaction with upstat.org_id set, so FORCE RLS shows only that org's
// rows even though the role holds no other grants.
type pgStaged struct{ pool *pgxpool.Pool }

// NewPgStaged wraps a read-only pool (the upstat_query role) as a StagedReader.
func NewPgStaged(pool *pgxpool.Pool) StagedReader { return &pgStaged{pool: pool} }

func (p *pgStaged) inOrg(ctx context.Context, orgID string, fn func(pgx.Tx) error) error {
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read-only tx
	if _, err := tx.Exec(ctx, `SELECT set_config('upstat.org_id', $1, true)`, orgID); err != nil {
		return err
	}
	return fn(tx)
}

func (p *pgStaged) Recent(ctx context.Context, orgID, monitorID string, since time.Time, limit int) (out []StagedRow, err error) {
	err = p.inOrg(ctx, orgID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT tick_id, monitor_id::text, region, scheduled_at, checked_at, ok, status_code, total_ms, cause
			FROM check_staging WHERE org_id = $1 AND monitor_id = $2 AND scheduled_at >= $3
			ORDER BY scheduled_at DESC LIMIT $4`, orgID, monitorID, since, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r StagedRow
			if err := rows.Scan(&r.TickID, &r.MonitorID, &r.Region, &r.ScheduledAt, &r.CheckedAt, &r.OK, &r.StatusCode, &r.TotalMs, &r.Cause); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func (p *pgStaged) Days(ctx context.Context, orgID string, monitorIDs []string, first time.Time) (out []StagedDay, err error) {
	if len(monitorIDs) == 0 {
		return nil, nil
	}
	err = p.inOrg(ctx, orgID, func(tx pgx.Tx) error {
		// Fold in Postgres (#404 S-R4): one row per monitor-day instead of
		// every staged row. Only passing latencies travel to Go (needed for
		// the merged nearest-rank p95), so a flush backlog bounded by the
		// caller's 24 h/90 d window cannot flood the response path.
		rows, err := tx.Query(ctx, `SELECT monitor_id::text,
			to_char(scheduled_at AT TIME ZONE 'UTC', 'YYYY-MM-DD') AS day,
			count(*)::bigint, count(*) FILTER (WHERE ok)::bigint,
			array_agg(total_ms ORDER BY scheduled_at) FILTER (WHERE ok)
			FROM check_staging WHERE org_id = $1 AND monitor_id = ANY($2::uuid[]) AND scheduled_at >= $3
			GROUP BY 1, 2 ORDER BY 1, 2`, orgID, monitorIDs, first)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var monitorID, day string
			var checks, passing int64
			var latencies []float64
			if err := rows.Scan(&monitorID, &day, &checks, &passing, &latencies); err != nil {
				return err
			}
			out = append(out, StagedDay{MonitorID: monitorID, Day: day, Checks: int(checks),
				Passing: int(passing), OKTotalMs: latencies})
		}
		return rows.Err()
	})
	return out, err
}
