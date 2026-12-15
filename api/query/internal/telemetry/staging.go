package telemetry

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// StagedReader reads not-yet-flushed check results from Postgres (#402).
// The production implementation is narrow: a read-only role with SELECT on
// check_staging only, scoped per request by the FORCE RLS tenant policy.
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
		rows, err := tx.Query(ctx, `SELECT monitor_id::text, to_char(scheduled_at AT TIME ZONE 'UTC', 'YYYY-MM-DD') AS day, ok, total_ms
			FROM check_staging WHERE org_id = $1 AND monitor_id = ANY($2::uuid[]) AND scheduled_at >= $3
			ORDER BY scheduled_at`, orgID, monitorIDs, first)
		if err != nil {
			return err
		}
		defer rows.Close()
		byKey := map[string]int{}
		for rows.Next() {
			var monitorID, day string
			var ok bool
			var totalMs float64
			if err := rows.Scan(&monitorID, &day, &ok, &totalMs); err != nil {
				return err
			}
			key := monitorID + "|" + day
			idx, seen := byKey[key]
			if !seen {
				out = append(out, StagedDay{MonitorID: monitorID, Day: day})
				idx = len(out) - 1
				byKey[key] = idx
			}
			out[idx].Checks++
			if ok {
				out[idx].Passing++
				out[idx].OKTotalMs = append(out[idx].OKTotalMs, totalMs)
			}
		}
		return rows.Err()
	})
	return out, err
}
