package repository

import (
	"context"
	"encoding/json"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cuesoftinc/upstat/api/common/internal/model"
)

// ── Last-good status bars (#406) ─────────────────────────────────────────
//
// The public status page's 90-day strips used to live in a 5-minute
// in-process cache backed by api/query, so a cold instance showed empty
// bars and every cache miss could wake ClickHouse. Each flush now
// recomputes the touched monitors' strips here from Postgres alone —
// flushed minute aggregates plus not-yet-flushed staged rows, the same
// union api/query merges — and upserts one snapshot per monitor in the
// same transaction. The public page reads snapshots and never calls
// ClickHouse in steady state. A snapshot is seeded from api/query only
// while none exists (the pre-#406 history gap); after that Postgres is
// the source of truth for bars. The ack/delete re-send window accepted
// for the minute aggregates (#402 D2) applies here too: rows already
// folded into a snapshot are not retracted.

// StatusBarsDays is the strip length the public page shows.
const StatusBarsDays = 90

// StatusBar is one monitor's snapshot payload, mirroring the shape the
// public page renders (service.UptimeSummary without the import cycle).
type StatusBar struct {
	Days      []model.UptimeDay `json:"days"`
	UptimePct *float64          `json:"uptime_pct"`
	P95Ms     *float64          `json:"p95_ms"`
}

func barPct(passing, checks int64) *float64 {
	if checks == 0 {
		return nil
	}
	v := math.Round(float64(passing)/float64(checks)*100000) / 1000
	return &v
}

// RefreshStatusBars recomputes snapshots for the given monitors and
// upserts them. Rows for other orgs/monitor ids in tx are out of scope:
// callers pass only the monitors their flush touched.
//
// A snapshot may hold history Postgres cannot yet reproduce: a strip
// seeded from ClickHouse (#406) covers days before check_agg_minute
// existed. Days earlier than the earliest Postgres bucket (or staged
// row) therefore keep their seeded values; Postgres becomes the source
// of truth day by day as buckets fill, and the overall percentage
// switches to the Postgres-computed one once any bucket exists.
func RefreshStatusBars(ctx context.Context, tx pgx.Tx, orgID string, monitorIDs []string, now time.Time) error {
	if len(monitorIDs) == 0 {
		return nil
	}
	bars, err := ComputeStatusBars(ctx, tx, orgID, monitorIDs, StatusBarsDays, now)
	if err != nil {
		return err
	}
	existing, err := StatusBars(ctx, tx, orgID, monitorIDs)
	if err != nil {
		return err
	}
	earliest, err := earliestBarDay(ctx, tx, orgID, monitorIDs)
	if err != nil {
		return err
	}
	for id, bar := range bars {
		bar = mergeSeededDays(bar, existing[id], earliest[id])
		bars[id] = bar
		payload := mustJSON(bar)
		if _, err := tx.Exec(ctx, `INSERT INTO status_bar_snapshot (org_id, monitor_id, days, payload, computed_at)
			VALUES ($1,$2,$3,$4,$5)
			ON CONFLICT (org_id, monitor_id) DO UPDATE SET
				days = EXCLUDED.days, payload = EXCLUDED.payload, computed_at = EXCLUDED.computed_at
			WHERE status_bar_snapshot.computed_at <= EXCLUDED.computed_at`,
			orgID, id, StatusBarsDays, payload, now.UTC()); err != nil {
			return err
		}
	}
	return nil
}

// earliestBarDay returns, per monitor, the first UTC day Postgres has
// any check data for (flushed buckets or staged rows), "" when none.
func earliestBarDay(ctx context.Context, tx pgx.Tx, orgID string, monitorIDs []string) (map[string]string, error) {
	out := map[string]string{}
	rows, err := tx.Query(ctx, `SELECT monitor_id::text, min(day)::text FROM (
			SELECT monitor_id, (bucket AT TIME ZONE 'UTC')::date AS day FROM check_agg_minute
			WHERE org_id = $1 AND monitor_id = ANY($2::uuid[])
			UNION ALL
			SELECT monitor_id, (scheduled_at AT TIME ZONE 'UTC')::date AS day FROM check_staging
			WHERE org_id = $1 AND monitor_id = ANY($2::uuid[])) d
		GROUP BY 1`, orgID, monitorIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, day string
		if err := rows.Scan(&id, &day); err != nil {
			return nil, err
		}
		out[id] = day
	}
	return out, rows.Err()
}

// mergeSeededDays keeps seeded day values for days before Postgres has
// any data (earliest == "" means Postgres has nothing: the seeded strip
// is returned whole). Days are ISO dates, so string order is chronological.
func mergeSeededDays(computed, seeded StatusBar, earliest string) StatusBar {
	if len(seeded.Days) == 0 {
		return computed
	}
	byDate := map[string]model.UptimeDay{}
	for _, d := range seeded.Days {
		byDate[d.Date] = d
	}
	if earliest == "" {
		// No Postgres data at all: nothing to merge into. Keep the
		// seeded strip whole; the next flush with data merges per-day.
		return seeded
	}
	merged := make([]model.UptimeDay, len(computed.Days))
	for i, d := range computed.Days {
		merged[i] = d
		if d.Date < earliest {
			if sd, ok := byDate[d.Date]; ok {
				merged[i] = sd
			}
		}
	}
	computed.Days = merged
	return computed
}

// ComputeStatusBars folds flushed minute aggregates and staged rows into
// 90-day strips plus a 24-hour p95, entirely in Postgres. It mirrors
// api/query's days()/Uptime() merge so a seeded snapshot and a computed
// one agree in shape and rounding.
func ComputeStatusBars(ctx context.Context, tx pgx.Tx, orgID string, monitorIDs []string, n int, now time.Time) (map[string]StatusBar, error) {
	if n <= 0 {
		n = StatusBarsDays
	}
	now = now.UTC()
	first := now.AddDate(0, 0, -(n - 1)).Truncate(24 * time.Hour)
	type tally struct{ checks, passing int64 }
	byDay := map[string]map[string]*tally{}
	total := map[string]*tally{}
	dayOf := func(id string) map[string]*tally {
		m := byDay[id]
		if m == nil {
			m = map[string]*tally{}
			byDay[id] = m
		}
		return m
	}
	totOf := func(id string) *tally {
		t := total[id]
		if t == nil {
			t = &tally{}
			total[id] = t
		}
		return t
	}
	add := func(id, day string, checks, passing int64) {
		d := dayOf(id)[day]
		if d == nil {
			d = &tally{}
			dayOf(id)[day] = d
		}
		d.checks += checks
		d.passing += passing
		t := totOf(id)
		t.checks += checks
		t.passing += passing
	}
	p95samples := map[string][]float64{}
	addSamples := func(id string, vals []float64) {
		p95samples[id] = append(p95samples[id], vals...)
	}

	// Flushed rows: per-day tallies from minute buckets.
	rows, err := tx.Query(ctx, `SELECT monitor_id::text,
			to_char(bucket AT TIME ZONE 'UTC', 'YYYY-MM-DD') AS day,
			coalesce(sum(checks),0)::bigint, coalesce(sum(passing),0)::bigint
		FROM check_agg_minute
		WHERE org_id = $1 AND monitor_id = ANY($2::uuid[]) AND bucket >= $3
		GROUP BY 1, 2 ORDER BY 1, 2`, orgID, monitorIDs, first)
	if err != nil {
		return nil, err
	}
	type dayRow struct {
		id, day      string
		checks, pass int64
	}
	var flushed []dayRow
	for rows.Next() {
		var r dayRow
		if err := rows.Scan(&r.id, &r.day, &r.checks, &r.pass); err != nil {
			rows.Close()
			return nil, err
		}
		flushed = append(flushed, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for _, r := range flushed {
		add(r.id, r.day, r.checks, r.pass)
	}

	// Not-yet-flushed rows: same fold over check_staging.
	srows, err := tx.Query(ctx, `SELECT monitor_id::text,
			to_char(scheduled_at AT TIME ZONE 'UTC', 'YYYY-MM-DD') AS day,
			count(*)::bigint, count(*) FILTER (WHERE ok)::bigint,
			array_agg(total_ms ORDER BY scheduled_at) FILTER (WHERE ok AND scheduled_at >= $4)
		FROM check_staging
		WHERE org_id = $1 AND monitor_id = ANY($2::uuid[]) AND scheduled_at >= $3
		GROUP BY 1, 2 ORDER BY 1, 2`, orgID, monitorIDs, first, now.Add(-24*time.Hour))
	if err != nil {
		return nil, err
	}
	type stagedRow struct {
		id, day      string
		checks, pass int64
		latencies    []float64
	}
	var staged []stagedRow
	for srows.Next() {
		var r stagedRow
		if err := srows.Scan(&r.id, &r.day, &r.checks, &r.pass, &r.latencies); err != nil {
			srows.Close()
			return nil, err
		}
		staged = append(staged, r)
	}
	if err := srows.Err(); err != nil {
		srows.Close()
		return nil, err
	}
	srows.Close()
	for _, r := range staged {
		add(r.id, r.day, r.checks, r.pass)
		addSamples(r.id, r.latencies)
	}

	// Flushed 24h passing latencies for the p95. The flushed side
	// filters on minute bucket start while the staged side filters on
	// scheduled_at (and api/query uses scheduled_at): sub-minute skew
	// at the 24 h edge, the same accepted class as #404 B-1.
	lrows, err := tx.Query(ctx, `SELECT monitor_id::text, array_agg(v)::double precision[]
		FROM check_agg_minute, unnest(ok_total_ms) AS v
		WHERE org_id = $1 AND monitor_id = ANY($2::uuid[]) AND bucket >= $3
		GROUP BY 1`, orgID, monitorIDs, now.Add(-24*time.Hour))
	if err != nil {
		return nil, err
	}
	for lrows.Next() {
		var id string
		var vals []float64
		if err := lrows.Scan(&id, &vals); err != nil {
			lrows.Close()
			return nil, err
		}
		addSamples(id, vals)
	}
	if err := lrows.Err(); err != nil {
		lrows.Close()
		return nil, err
	}
	lrows.Close()

	out := map[string]StatusBar{}
	for _, id := range monitorIDs {
		strip := make([]model.UptimeDay, 0, n)
		for d := first; !d.After(now); d = d.AddDate(0, 0, 1) {
			key := d.Format("2006-01-02")
			t := byDay[id][key]
			day := model.UptimeDay{Date: key, UptimePct: nil}
			if t == nil {
				t = &tally{}
			}
			day.UptimePct = barPct(t.passing, t.checks)
			if t.checks > 0 {
				day.DownMinutes = int(math.Round(float64(t.checks-t.passing) / float64(t.checks) * 1440))
			}
			strip = append(strip, day)
		}
		var p95 *float64
		if vals := p95samples[id]; len(vals) > 0 {
			sort.Float64s(vals)
			v := math.Round(vals[int(0.95*float64(len(vals)-1))])
			p95 = &v
		}
		tot := total[id]
		if tot == nil {
			tot = &tally{}
		}
		out[id] = StatusBar{Days: strip, UptimePct: barPct(tot.passing, tot.checks), P95Ms: p95}
	}
	return out, nil
}

// StatusBars returns stored snapshots for the given monitors, keyed by
// monitor id. Monitors without a snapshot — or whose single row is
// corrupt (skipped here, treated as missing by callers) — are absent.
func StatusBars(ctx context.Context, tx pgx.Tx, orgID string, monitorIDs []string) (map[string]StatusBar, error) {
	out := map[string]StatusBar{}
	if len(monitorIDs) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT monitor_id::text, payload FROM status_bar_snapshot
		WHERE org_id = $1 AND monitor_id = ANY($2::uuid[])`, orgID, monitorIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var bar StatusBar
		if err := json.Unmarshal(raw, &bar); err != nil {
			// One corrupt row must not suppress every other monitor's
			// bars or block seeding this one (audit D-audit-4): skip
			// it — the caller treats the monitor as unseeded.
			continue
		}
		out[id] = bar
	}
	return out, rows.Err()
}

// StatusBarAges fills ages[id] with each stored snapshot's computed_at.
func StatusBarAges(ctx context.Context, tx pgx.Tx, orgID string, monitorIDs []string, ages map[string]time.Time) error {
	if len(monitorIDs) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT monitor_id::text, computed_at FROM status_bar_snapshot
		WHERE org_id = $1 AND monitor_id = ANY($2::uuid[])`, orgID, monitorIDs)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var at time.Time
		if err := rows.Scan(&id, &at); err != nil {
			return err
		}
		ages[id] = at
	}
	return rows.Err()
}

// SaveStatusBars inserts snapshots only where none exists yet (the
// one-time api/query seed): a flush snapshot written meanwhile always
// wins, so a slow seed can never clobber fresher bars.
func SaveStatusBars(ctx context.Context, tx pgx.Tx, orgID string, bars map[string]StatusBar, now time.Time) error {
	for id, bar := range bars {
		if len(bar.Days) == 0 {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO status_bar_snapshot (org_id, monitor_id, days, payload, computed_at)
			VALUES ($1,$2,$3,$4,$5)
			ON CONFLICT (org_id, monitor_id) DO NOTHING`,
			orgID, id, StatusBarsDays, mustJSON(bar), now.UTC()); err != nil {
			return err
		}
	}
	return nil
}
