package telemetry

import (
	"context"
	"testing"
	"time"
)

// fakeStaged is an in-memory StagedReader for overlay tests (#402).
type fakeStaged struct {
	recent []StagedRow
	days   []StagedDay
}

func (f *fakeStaged) Recent(context.Context, string, string, time.Time, int) ([]StagedRow, error) {
	return f.recent, nil
}

func (f *fakeStaged) Days(context.Context, string, []string, time.Time) ([]StagedDay, error) {
	return f.days, nil
}

// chRows is a Reader returning canned check_results-shaped rows, so the
// merge tests exercise the both-stores path (not just the staged side).
type chRows struct{ rows []map[string]any }

func (c chRows) Rows(context.Context, string, string, map[string]string) ([]map[string]any, error) {
	return c.rows, nil
}

func chRow(tick, region string, at time.Time, ok float64, code, ms int) map[string]any {
	return map[string]any{"tick_id": tick, "region": region, "ok": ok, "status_code": float64(code),
		"total_ms": float64(ms), "checked_at": at.UTC().Format("2006-01-02 15:04:05.999999999"), "cause": ""}
}

// TestHistoryMergesStagedRows (#402): not-yet-flushed rows appear in
// recent_checks, interleaved oldest-first, and a row present in both stores
// (ack/delete race window) shows once.
func TestHistoryMergesStagedRows(t *testing.T) {
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	s := &Service{CH: chRows{rows: []map[string]any{
		chRow("t-flushed", "us-central1", now.Add(-time.Hour), 1, 200, 100),
		chRow("t-both", "us-central1", now.Add(-2*time.Hour), 1, 200, 50),
	}}, Now: func() time.Time { return now }}
	s.Staged = &fakeStaged{recent: []StagedRow{
		{TickID: "t-both", MonitorID: "m1", Region: "us-central1", CheckedAt: now.Add(-2 * time.Hour), OK: true, StatusCode: 200, TotalMs: 50},
		{TickID: "t-new", MonitorID: "m1", Region: "us-central1", CheckedAt: now.Add(-time.Minute), OK: false, StatusCode: 500, TotalMs: 900, Cause: "status"},
	}}
	h, err := s.History(context.Background(), org, "m1")
	if err != nil {
		t.Fatal(err)
	}
	if len(h.RecentChecks) != 3 {
		t.Fatalf("recent = %d; want flushed + both-deduped + staged-new: %+v", len(h.RecentChecks), h.RecentChecks)
	}
	ids := []string{h.RecentChecks[0].ID, h.RecentChecks[1].ID, h.RecentChecks[2].ID}
	want := []string{"t-both:us-central1", "t-flushed:us-central1", "t-new:us-central1"}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("order = %v; want oldest first %v", ids, want)
		}
	}
	if h.RecentChecks[2].Up || h.RecentChecks[2].StatusCode != 500 {
		t.Fatalf("staged row fields wrong: %+v", h.RecentChecks[2])
	}
}

// TestHistoryWithoutStagedIsClickHouseOnly (#402): a nil Staged keeps the
// previous behaviour exactly (recorder returns no rows).
func TestHistoryWithoutStagedIsClickHouseOnly(t *testing.T) {
	s, _ := recorded()
	h, err := s.History(context.Background(), org, "m1")
	if err != nil {
		t.Fatal(err)
	}
	if len(h.RecentChecks) != 0 {
		t.Fatalf("recent = %d; want 0 with no staged reader", len(h.RecentChecks))
	}
}

// TestUptimeMergesStagedTallies (#402): staged checks land in today's strip
// and in the overall percentage even with an empty ClickHouse.
func TestUptimeMergesStagedTallies(t *testing.T) {
	s, _ := recorded()
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	today := now.Format("2006-01-02")
	s.Staged = &fakeStaged{days: []StagedDay{
		{MonitorID: "m1", Day: today, Checks: 4, Passing: 3, OKTotalMs: []float64{100, 200, 300}},
	}}
	out, err := s.Uptime(context.Background(), org, []string{"m1"}, 7)
	if err != nil {
		t.Fatal(err)
	}
	sum := out["m1"]
	if sum.UptimePct == nil || *sum.UptimePct != 75 {
		t.Fatalf("uptime pct = %v; want 75 from staged tallies", sum.UptimePct)
	}
	found := false
	for _, d := range sum.Days {
		if d.Date == today {
			found = true
			if d.UptimePct == nil || *d.UptimePct != 75 {
				t.Fatalf("today strip = %+v; want 75", d)
			}
		}
	}
	if !found {
		t.Fatalf("today missing from strip: %+v", sum.Days)
	}
	if sum.P95Ms == nil {
		t.Fatal("p95 missing; want staged-sample p95")
	}
}
