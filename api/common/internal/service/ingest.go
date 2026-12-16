package service

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cuesoftinc/upstat/api/common/internal/repository"
)

// IngestWatermarks returns one org's last-ingested timestamps by signal
// (#404): analytics compares them against its last pass to skip ClickHouse
// queries for quiet orgs. A missing signal means "unknown — query".
func (s *Services) IngestWatermarks(ctx context.Context, orgID string) (map[string]time.Time, error) {
	var out map[string]time.Time
	err := s.DB.AsOrg(ctx, orgID, func(tx pgx.Tx) error {
		var err error
		out, err = repository.Watermarks(ctx, tx, orgID)
		return err
	})
	return out, err
}

// CheckSLICounts returns completed/passing counts for one monitor over
// [from, to) from the Postgres minute aggregates plus not-yet-flushed
// staged rows (#404) — the check-based SLI without touching ClickHouse.
func (s *Services) CheckSLICounts(ctx context.Context, orgID, monitorID string, from, to time.Time) (checks, passing int64, err error) {
	from, to = from.UTC(), to.UTC()
	err = s.DB.AsOrg(ctx, orgID, func(tx pgx.Tx) error {
		checks, passing, err = repository.CheckCounts(ctx, tx, orgID, monitorID, from, to)
		if err != nil {
			return err
		}
		staged, err := repository.StagedSince(ctx, tx, orgID, monitorID, from, 100000)
		if err != nil {
			return err
		}
		for _, r := range staged {
			if !r.ScheduledAt.Before(to) {
				continue
			}
			checks++
			if r.OK {
				passing++
			}
		}
		return nil
	})
	return checks, passing, err
}
