package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	kgo "github.com/segmentio/kafka-go"

	"github.com/cuesoftinc/upstat/api/common/internal/auth"
	"github.com/cuesoftinc/upstat/api/common/internal/config"
	"github.com/cuesoftinc/upstat/api/common/internal/model"
	"github.com/cuesoftinc/upstat/api/common/internal/outbox"
	"github.com/cuesoftinc/upstat/api/common/internal/repository"
	"github.com/cuesoftinc/upstat/api/common/internal/service"
	"github.com/cuesoftinc/upstat/api/common/migrations"
	"github.com/cuesoftinc/upstat/api/common/pkg/bus"
	"github.com/cuesoftinc/upstat/api/common/pkg/snapshot"
	"github.com/cuesoftinc/upstat/api/common/pkg/store"
	"github.com/cuesoftinc/upstat/api/common/pkg/testenv"
)

// These tests run against a real Postgres (TEST_DATABASE_URL, a superuser
// URL). Each test gets a fresh database owned by a non-superuser role, so
// row-level security is enforced as in production.

type fakeProber struct {
	mu        sync.Mutex
	calls     []string
	fail      map[string]bool
	runStatus string
	// onCheck runs inside each probe call, before it answers.
	onCheck func()
}

func (p *fakeProber) Check(_ context.Context, region string, req service.CheckRequest) (*service.CheckResponse, error) {
	if p.onCheck != nil {
		p.onCheck()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, region+" "+req.Target)
	if p.fail[region] {
		return nil, errors.New("probe unreachable")
	}
	return &service.CheckResponse{OK: true, StatusCode: 200, TotalMs: 123}, nil
}

func (p *fakeProber) Run(context.Context, string, service.RunRequest) (*service.RunResponse, error) {
	p.mu.Lock()
	status := p.runStatus
	p.mu.Unlock()
	if status == "" {
		status = "pass"
	}
	return &service.RunResponse{Steps: []model.SyntheticStepResult{{Index: 1, Kind: "http", Summary: "GET https://example.com", Status: status, DurationMs: 50}}}, nil
}

func (p *fakeProber) setRunStatus(status string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.runStatus = status
}

type fakeResults struct{ sent []service.CheckResult }

func (r *fakeResults) Send(_ context.Context, rs []service.CheckResult) error {
	r.sent = append(r.sent, rs...)
	return nil
}

type fakeTelemetry struct {
	mu      sync.Mutex
	calls   int
	hasData bool
}

func (t *fakeTelemetry) History(context.Context, string, string) (map[string]any, error) {
	return map[string]any{}, nil
}
func (t *fakeTelemetry) Uptime(_ context.Context, _ string, ids []string, _ int) (map[string]service.UptimeSummary, error) {
	out := map[string]service.UptimeSummary{}
	for _, id := range ids {
		p := 99.5
		out[id] = service.UptimeSummary{Days: []model.UptimeDay{}, UptimePct: &p}
	}
	return out, nil
}
func (t *fakeTelemetry) HasData(context.Context, string) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls++
	return t.hasData, nil
}
func (t *fakeTelemetry) Presence(context.Context, string, []string) (map[string]service.Presence, error) {
	return map[string]service.Presence{}, nil
}
func (t *fakeTelemetry) Replay(context.Context, string, service.ReplayRequest) (map[string]any, error) {
	return map[string]any{}, nil
}

func (t *fakeTelemetry) callCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.calls
}

func (t *fakeTelemetry) resetCalls() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls = 0
}

func (t *fakeTelemetry) setHasData(has bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.hasData = has
}

type env struct {
	s         *service.Services
	db        *repository.DB
	blobs     *store.Memory
	prober    *fakeProber
	results   *fakeResults
	telemetry *fakeTelemetry
}

func newEnv(t *testing.T) *env {
	t.Helper()
	admin := testenv.Require(t, "TEST_DATABASE_URL")
	ctx := context.Background()
	root, err := pgxpool.New(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	name := fmt.Sprintf("upstat_test_%d", rand.Int63())
	for _, stmt := range []string{
		`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'upstat_app') THEN CREATE ROLE upstat_app LOGIN PASSWORD 'app'; END IF; END $$`,
		`CREATE DATABASE ` + name + ` OWNER upstat_app`,
	} {
		if _, err := root.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		r, err := pgxpool.New(context.Background(), admin)
		if err == nil {
			_, _ = r.Exec(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
			r.Close()
		}
	})
	url := strings.Replace(strings.Replace(admin, "postgres:postgres@", "upstat_app:app@", 1), "/postgres?", "/"+name+"?", 1)
	db, err := repository.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := migrations.Apply(ctx, db.Pool); err != nil {
		t.Fatal(err)
	}
	blobs := store.NewMemory("upstat/test")
	blobs.Before = func(op string) {
		if n := db.Pool.Stat().AcquiredConns(); n != 0 {
			t.Errorf("storage %s while %d pooled connection(s) are held (the staging pool has one)", op, n)
		}
	}
	prober := &fakeProber{fail: map[string]bool{}}
	results := &fakeResults{}
	cfg := &config.Config{Probes: map[string]string{"us-central1": "http://p1", "us-east4": "http://p2"}, MonitorCapPerOrg: 5,
		VerificationSecret: "test-verification-secret"}
	telemetry := &fakeTelemetry{hasData: true}
	return &env{s: service.New(db, blobs, cfg, prober, telemetry, results), db: db, blobs: blobs, prober: prober, results: results, telemetry: telemetry}
}

// signIn creates a user and returns them as a caller with their active org.
func (e *env) signIn(t *testing.T, email string) *service.Caller {
	t.Helper()
	ctx := context.Background()
	users := service.AuthUsers{S: e.s}
	if err := users.CreateUser(ctx, authUser(email)); err != nil {
		t.Fatal(err)
	}
	u, err := users.GetUser(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	c, err := e.s.CallerFor(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (e *env) refresh(t *testing.T, c *service.Caller) *service.Caller {
	t.Helper()
	n, err := e.s.CallerFor(context.Background(), c.UserID)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *env) withOrg(t *testing.T, email, org string) *service.Caller {
	t.Helper()
	c := e.signIn(t, email)
	if _, err := e.s.CreateOrg(context.Background(), c, org, "Africa/Lagos"); err != nil {
		t.Fatal(err)
	}
	return e.refresh(t, c)
}

func code(err error) string {
	var se *service.Error
	if errors.As(err, &se) {
		return se.Code
	}
	if err != nil {
		return "error: " + err.Error()
	}
	return ""
}

func ptr[T any](v T) *T { return &v }

func TestTenancyAndMonitorRules(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ada := e.withOrg(t, "ada@example.com", "Acme")
	bob := e.withOrg(t, "bob@example.com", "Bobco")

	m, err := e.s.CreateMonitor(ctx, ada, service.MonitorInput{Name: ptr("Homepage"), Target: ptr("https://example.com")})
	if err != nil {
		t.Fatal(err)
	}
	if m.Status != "pending" || m.MinFailingRegions != 2 || m.IntervalSeconds != 60 {
		t.Fatalf("defaults: %+v", m)
	}
	if _, err := e.s.GetMonitor(ctx, bob, m.ID); code(err) != "not_found" {
		t.Fatalf("cross-org read: %v", err)
	}
	if list, _ := e.s.ListMonitors(ctx, bob); len(list) != 0 {
		t.Fatalf("bob sees %d monitors", len(list))
	}
	// Row-level security holds even if the repository forgot the org.
	_ = e.db.AsOrg(ctx, bob.OrgID, func(tx pgx.Tx) error {
		if _, err := repository.GetMonitor(ctx, tx, m.ID); !errors.Is(err, repository.ErrNotFound) {
			t.Fatalf("RLS let another org read the row: %v", err)
		}
		return nil
	})

	cases := []struct {
		in   service.MonitorInput
		want string
	}{
		{service.MonitorInput{Name: ptr("Homepage"), Target: ptr("https://example.com")}, "name_taken"},
		{service.MonitorInput{Name: ptr("t"), Target: ptr("https://example.com"), TimeoutSeconds: ptr(60), IntervalSeconds: ptr(60)}, "timeout_gte_interval"},
		{service.MonitorInput{Name: ptr("t"), Target: ptr("https://user:pass@example.com")}, "invalid_target"},
		{service.MonitorInput{Name: ptr("t"), Target: ptr("http://169.254.169.254/latest")}, "target_not_allowed"},
		{service.MonitorInput{Name: ptr("t"), Target: ptr("http://10.0.0.5")}, "target_not_allowed"},
		{service.MonitorInput{Name: ptr("t"), Target: ptr("ftp://example.com")}, "invalid_target"},
		{service.MonitorInput{Name: ptr("t"), Target: ptr("https://example.com"), IntervalSeconds: ptr(30)}, "invalid_interval"},
		{service.MonitorInput{Name: ptr("t"), Target: ptr("https://example.com"), Regions: ptr([]string{"mars"})}, "invalid_region"},
	}
	for _, tc := range cases {
		if _, err := e.s.CreateMonitor(ctx, ada, tc.in); code(err) != tc.want {
			t.Errorf("%+v: got %q, want %q", tc.in, code(err), tc.want)
		}
	}

	// Pausing freezes status at paused; resuming starts from pending.
	paused, err := e.s.UpdateMonitor(ctx, ada, m.ID, service.MonitorInput{Active: ptr(false)})
	if err != nil || paused.Status != "paused" {
		t.Fatalf("pause: %v %+v", err, paused)
	}
	resumed, err := e.s.UpdateMonitor(ctx, ada, m.ID, service.MonitorInput{Active: ptr(true)})
	if err != nil || resumed.Status != "pending" {
		t.Fatalf("resume: %v %+v", err, resumed)
	}
}

func TestOnboardingPersistsHasData(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")

	out, err := e.s.Onboarding(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if !out.HasData {
		t.Fatal("first onboarding did not report data")
	}
	if got := e.telemetry.callCount(); got != 1 {
		t.Fatalf("telemetry calls = %d, want 1", got)
	}
	var stored bool
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT has_data FROM orgs WHERE id = $1`, c.OrgID).Scan(&stored)
	}); err != nil {
		t.Fatal(err)
	}
	if !stored {
		t.Fatal("has_data was not stored on the org")
	}

	e.telemetry.resetCalls()
	out, err = e.s.Onboarding(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if !out.HasData {
		t.Fatal("cached has_data was not returned")
	}
	if got := e.telemetry.callCount(); got != 0 {
		t.Fatalf("telemetry calls after persistence = %d, want 0", got)
	}
}

func TestOnboardingDoesNotCacheAbsentData(t *testing.T) {
	e := newEnv(t)
	e.telemetry.setHasData(false)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")

	for i := 0; i < 2; i++ {
		out, err := e.s.Onboarding(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		if out.HasData {
			t.Fatalf("call %d reported data that was never sent", i+1)
		}
	}
	if got := e.telemetry.callCount(); got != 2 {
		t.Fatalf("telemetry calls = %d, want 2", got)
	}
	var stored bool
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT has_data FROM orgs WHERE id = $1`, c.OrgID).Scan(&stored)
	}); err != nil {
		t.Fatal(err)
	}
	if stored {
		t.Fatal("a false has_data answer was cached")
	}
}

func TestSetOrgHasDataIsIdempotent(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")

	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return repository.SetOrgHasData(ctx, tx, c.OrgID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return repository.SetOrgHasData(ctx, tx, c.OrgID)
	}); err != nil {
		t.Fatalf("second SetOrgHasData: %v", err)
	}
	var stored bool
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT has_data FROM orgs WHERE id = $1`, c.OrgID).Scan(&stored)
	}); err != nil {
		t.Fatal(err)
	}
	if !stored {
		t.Fatal("has_data was not stored")
	}
}

func TestOnboardingReturnsHasDataWhenItCannotBePersisted(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	if _, err := e.db.Pool.Exec(ctx, `CREATE FUNCTION reject_org_update() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'org updates are blocked'; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Pool.Exec(ctx, `CREATE TRIGGER reject_org_update BEFORE UPDATE ON orgs
		FOR EACH ROW EXECUTE FUNCTION reject_org_update()`); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	out, err := e.s.Onboarding(ctx, c)
	if err != nil {
		t.Fatalf("onboarding failed when the cache write failed: %v", err)
	}
	if !out.HasData {
		t.Fatal("has_data should still be returned when the write fails")
	}
	if got := e.telemetry.callCount(); got != 1 {
		t.Fatalf("telemetry calls = %d, want 1", got)
	}
	var stored bool
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT has_data FROM orgs WHERE id = $1`, c.OrgID).Scan(&stored)
	}); err != nil {
		t.Fatal(err)
	}
	if stored {
		t.Fatal("has_data was persisted despite the rejected update")
	}
	if !strings.Contains(logs.String(), "has_data not persisted") {
		t.Fatalf("write failure was not logged: %s", logs.String())
	}

	out, err = e.s.Onboarding(ctx, c)
	if err != nil {
		t.Fatalf("onboarding failed on retry after the cache write failed: %v", err)
	}
	if !out.HasData {
		t.Fatal("has_data should still be returned on retry")
	}
	if got := e.telemetry.callCount(); got != 2 {
		t.Fatalf("telemetry calls after failed cache write = %d, want 2", got)
	}
}

func TestRolesAndInvites(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.withOrg(t, "owner@example.com", "Acme")
	if _, err := e.s.InviteMember(ctx, owner, "viewer@example.com", "viewer"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.InviteMember(ctx, owner, "viewer@example.com", "viewer"); code(err) != "already_member" {
		t.Fatalf("duplicate invite: %v", err)
	}
	viewer := e.signIn(t, "viewer@example.com")
	if viewer.OrgID != owner.OrgID || viewer.Role != "viewer" {
		t.Fatalf("invite not claimed on sign-in: %+v", viewer)
	}
	if _, err := e.s.CreateMonitor(ctx, viewer, service.MonitorInput{Name: ptr("x"), Target: ptr("https://example.com")}); code(err) != "forbidden" {
		t.Fatalf("viewer created a monitor: %v", err)
	}
	if _, err := e.s.ListMonitors(ctx, viewer); err != nil {
		t.Fatalf("viewer can't read: %v", err)
	}
	members, _ := e.s.ListMembers(ctx, owner)
	var ownerRow string
	for _, m := range members {
		if m.Role == "owner" {
			ownerRow = m.ID
		}
	}
	if err := e.s.RemoveMember(ctx, owner, ownerRow); code(err) != "last_owner" {
		t.Fatalf("removed the last owner: %v", err)
	}
	stranger := e.signIn(t, "nobody@example.com")
	if _, err := e.s.ListMonitors(ctx, stranger); code(err) != "not_found" {
		t.Fatalf("no-org caller: %v", err)
	}
}

func TestRunChecksRelaysEachRegion(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	m, err := e.s.CreateMonitor(ctx, c, service.MonitorInput{Name: ptr("Homepage"), Target: ptr("https://example.com")})
	if err != nil {
		t.Fatal(err)
	}
	_ = e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE monitors SET next_run_at = now() - interval '5 seconds'`)
		return err
	})
	e.prober.fail["us-east4"] = true
	if err := e.s.RunChecks(ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.prober.calls) != 2 {
		t.Fatalf("probe calls %v", e.prober.calls)
	}
	var results []map[string]any
	_ = e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		rows, _ := tx.Query(ctx, `SELECT payload FROM outbox WHERE event = $1 ORDER BY id`, bus.EventSyntheticResult)
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			_ = rows.Scan(&raw)
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			results = append(results, p)
		}
		return nil
	})
	missing := 0
	for _, r := range results {
		if r["missing"] == true {
			missing++
		}
	}
	if len(results) != 2 || missing != 1 || len(e.results.sent) != 1 {
		t.Fatalf("results %v, telemetry %d", results, len(e.results.sent))
	}
	got, _ := e.s.GetMonitor(ctx, c, m.ID)
	if got.LastCheckedAt == nil || got.LastResponseTimeMs == nil || *got.LastResponseTimeMs != 123 {
		t.Fatalf("last check not recorded: %+v", got)
	}
	e.prober.calls = nil
	if err := e.s.RunChecks(ctx); err != nil || len(e.prober.calls) != 0 {
		t.Fatalf("a second pass re-ran the same slot: %v %v", err, e.prober.calls)
	}
}

func transition(m *model.Monitor, org string, seq int, from, to string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"id": uuid.NewString(), "monitor_id": m.ID, "org_id": org, "seq": seq, "from": from, "to": to,
		"cause": "timeout", "at": time.Now().UTC(), "regions": map[string]bool{"us-central1": false}, "consecutive_failures": 3})
	return raw
}

func TestSyntheticFailuresAlertAtThresholdAndRecover(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	check, err := e.s.CreateSynthetic(ctx, c, service.SyntheticInput{Name: ptr("Checkout flow"), Kind: ptr("multi_step"), IntervalSeconds: ptr(300),
		Steps: &[]service.StepInput{{Kind: "http", Method: "GET", URL: "https://example.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	runNow := func(status string) { e.scheduledRun(t, c, check.ID, status) }
	countEvents := func() int {
		return e.count(t, `SELECT count(*) FROM outbox WHERE event = $1`, bus.EventSyntheticTransition)
	}
	// Below the threshold a failure is stored but alerts no one.
	runNow("fail")
	runNow("fail")
	if n := countEvents(); n != 0 {
		t.Fatalf("transitions below threshold: %d", n)
	}
	if got, _ := e.s.GetSynthetic(ctx, c, check.ID); got.Status != "pending" {
		t.Fatalf("status below threshold: %+v", got)
	}
	// The third consecutive failure crosses the threshold.
	runNow("fail")
	if n := countEvents(); n != 1 {
		t.Fatalf("transition at threshold: %d", n)
	}
	if got, _ := e.s.GetSynthetic(ctx, c, check.ID); got.Status != "down" {
		t.Fatalf("status at threshold: %+v", got)
	}
	// Further failures while down do not re-alert.
	runNow("fail")
	if n := countEvents(); n != 1 {
		t.Fatalf("transitions while down: %d", n)
	}
	// Deliver the queued down transition: it opens one synthetic incident.
	var payload []byte
	err = e.db.Pool.QueryRow(ctx, `SELECT payload FROM outbox WHERE event = $1 ORDER BY id LIMIT 1`, bus.EventSyntheticTransition).Scan(&payload)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := e.s.OnSyntheticTransition(ctx, payload); err != nil {
			t.Fatal(err)
		}
	}
	incidents, _ := e.s.ListIncidents(ctx, c)
	if len(incidents) != 1 || incidents[0].Source != "synthetic" || incidents[0].SyntheticCheckID == nil || *incidents[0].SyntheticCheckID != check.ID || incidents[0].Status != "investigating" {
		t.Fatalf("incidents %+v", incidents)
	}
	// Recovery emits down -> up and closes the incident.
	runNow("pass")
	if n := countEvents(); n != 2 {
		t.Fatalf("recovery transition: %d", n)
	}
	err = e.db.Pool.QueryRow(ctx, `SELECT payload FROM outbox WHERE event = $1 ORDER BY id DESC LIMIT 1`, bus.EventSyntheticTransition).Scan(&payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.s.OnSyntheticTransition(ctx, payload); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.s.GetSynthetic(ctx, c, check.ID); got.Status != "up" {
		t.Fatalf("status after recovery: %+v", got)
	}
	inc, _ := e.s.GetIncident(ctx, c, incidents[0].ID)
	if inc.Status != "resolved" {
		t.Fatalf("incident not closed on recovery: %+v", inc)
	}
}

// TestSyntheticManualFlow is the manual E2E evidence for #388 (audit step A7):
// create -> fail x3 -> down + incident -> pass -> recovered, driven through
// the real service and consumer against Postgres.
func TestSyntheticManualFlow(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	check, err := e.s.CreateSynthetic(ctx, c, service.SyntheticInput{Name: ptr("Checkout flow"), Kind: ptr("multi_step"), IntervalSeconds: ptr(300),
		Steps: &[]service.StepInput{{Kind: "http", Method: "GET", URL: "https://example.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("created check %s status=%s", check.ID, check.Status)
	run := func(status string) {
		e.scheduledRun(t, c, check.ID, status)
		got, _ := e.s.GetSynthetic(ctx, c, check.ID)
		t.Logf("run %s -> check status %s", status, got.Status)
	}
	for range 3 {
		run("fail")
	}
	deliver := func(desc bool) {
		var payload []byte
		q := `SELECT payload FROM outbox WHERE event = $1 ORDER BY id`
		if desc {
			q = `SELECT payload FROM outbox WHERE event = $1 ORDER BY id DESC LIMIT 1`
		} else {
			q += ` LIMIT 1`
		}
		if err := e.db.Pool.QueryRow(ctx, q, bus.EventSyntheticTransition).Scan(&payload); err != nil {
			t.Fatal(err)
		}
		if err := e.s.OnSyntheticTransition(ctx, payload); err != nil {
			t.Fatal(err)
		}
	}
	deliver(false)
	incidents, _ := e.s.ListIncidents(ctx, c)
	if len(incidents) != 1 || incidents[0].Source != "synthetic" {
		t.Fatalf("after down: %+v", incidents)
	}
	t.Logf("incident %s opened (%s)", incidents[0].Key, incidents[0].Status)
	run("pass")
	deliver(true)
	inc, _ := e.s.GetIncident(ctx, c, incidents[0].ID)
	if inc.Status != "resolved" {
		t.Fatalf("after recovery: %+v", inc)
	}
	t.Logf("incident %s resolved", inc.Key)
}

// scheduledRun runs one check once on the scheduled path (the path that
// alerts); manual RunSyntheticNow runs never alert.
func (e *env) scheduledRun(t *testing.T, c *service.Caller, checkID, status string) {
	t.Helper()
	e.prober.setRunStatus(status)
	check, err := e.s.GetSynthetic(context.Background(), c, checkID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.RunSyntheticScheduled(context.Background(), *check); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteDownSyntheticResolvesIncident(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	check, err := e.s.CreateSynthetic(ctx, c, service.SyntheticInput{Name: ptr("Checkout flow"), Kind: ptr("multi_step"), IntervalSeconds: ptr(300),
		Steps: &[]service.StepInput{{Kind: "http", Method: "GET", URL: "https://example.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		e.scheduledRun(t, c, check.ID, "fail")
	}
	var payload []byte
	if err := e.db.Pool.QueryRow(ctx, `SELECT payload FROM outbox WHERE event = $1 ORDER BY id LIMIT 1`, bus.EventSyntheticTransition).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if err := e.s.OnSyntheticTransition(ctx, payload); err != nil {
		t.Fatal(err)
	}
	incidents, _ := e.s.ListIncidents(ctx, c)
	if len(incidents) != 1 || incidents[0].Status != "investigating" {
		t.Fatalf("incidents %+v", incidents)
	}
	if err := e.s.DeleteSynthetic(ctx, c, check.ID); err != nil {
		t.Fatal(err)
	}
	inc, _ := e.s.GetIncident(ctx, c, incidents[0].ID)
	if inc.Status != "resolved" {
		t.Fatalf("incident after delete: %+v", inc)
	}
	tl, _ := e.s.Timeline(ctx, c, inc.ID)
	if len(tl) == 0 || tl[len(tl)-1].Body == "" {
		t.Fatalf("timeline %+v", tl)
	}
}

func TestSyntheticManualRunsDoNotAlert(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	check, err := e.s.CreateSynthetic(ctx, c, service.SyntheticInput{Name: ptr("Checkout flow"), Kind: ptr("multi_step"), IntervalSeconds: ptr(300),
		Steps: &[]service.StepInput{{Kind: "http", Method: "GET", URL: "https://example.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	// Three manual "Run once" failures must not transition or alert.
	for range 3 {
		e.prober.setRunStatus("fail")
		if _, err := e.s.RunSyntheticNow(ctx, c, check.ID); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.count(t, `SELECT count(*) FROM outbox WHERE event = $1`, bus.EventSyntheticTransition); n != 0 {
		t.Fatalf("manual runs produced %d transitions, want 0", n)
	}
	if got, _ := e.s.GetSynthetic(ctx, c, check.ID); got.Status != "pending" {
		t.Fatalf("manual runs changed status: %+v", got)
	}
	// Scheduled failures still alert at the threshold.
	for range 3 {
		e.scheduledRun(t, c, check.ID, "fail")
	}
	if n := e.count(t, `SELECT count(*) FROM outbox WHERE event = $1`, bus.EventSyntheticTransition); n != 1 {
		t.Fatalf("scheduled runs produced %d transitions, want 1", n)
	}
}

func TestSyntheticRuleRequiresCheckSelection(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	if _, err := e.s.CreateRule(ctx, c, service.RuleInput{Name: ptr("Synth"), Signal: ptr("synthetic"), Thresholds: &model.Thresholds{Crit: 1}}); code(err) != "bad_shape" {
		t.Fatalf("synthetic rule without check:: %v", err)
	}
	for _, q := range []string{"xcheck:foo", "check:"} {
		if _, err := e.s.CreateRule(ctx, c, service.RuleInput{Name: ptr("Synth"), Signal: ptr("synthetic"),
			QueryString: ptr(q), Thresholds: &model.Thresholds{Crit: 1}}); code(err) != "bad_shape" {
			t.Fatalf("synthetic rule with unmatchable query %q: %v", q, err)
		}
	}
	if _, err := e.s.CreateRule(ctx, c, service.RuleInput{Name: ptr("Synth"), Signal: ptr("synthetic"),
		QueryString: ptr("check:Checkout"), Thresholds: &model.Thresholds{Crit: 1}}); err != nil {
		t.Fatalf("synthetic rule with check:: %v", err)
	}
	if _, err := e.s.CreateRule(ctx, c, service.RuleInput{Name: ptr("SynthQuoted"), Signal: ptr("synthetic"),
		QueryString: ptr(`check:"Checkout flow"`), Thresholds: &model.Thresholds{Crit: 1}}); err != nil {
		t.Fatalf("synthetic rule with quoted check:: %v", err)
	}
}

func TestSyntheticOutOfOrderTransitionIsIgnored(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	check, err := e.s.CreateSynthetic(ctx, c, service.SyntheticInput{Name: ptr("Checkout flow"), Kind: ptr("multi_step"), IntervalSeconds: ptr(300),
		Steps: &[]service.StepInput{{Kind: "http", Method: "GET", URL: "https://example.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	// Produce down (seq 1) then up (seq 2) via scheduled runs, as the producer does.
	for range 3 {
		e.scheduledRun(t, c, check.ID, "fail")
	}
	e.scheduledRun(t, c, check.ID, "pass")
	// Deliver the newer up first, then replay the older down: seq 1 is stale.
	var upPayload []byte
	if err := e.db.Pool.QueryRow(ctx, `SELECT payload FROM outbox WHERE event = $1 ORDER BY id DESC LIMIT 1`, bus.EventSyntheticTransition).Scan(&upPayload); err != nil {
		t.Fatal(err)
	}
	if err := e.s.OnSyntheticTransition(ctx, upPayload); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := e.db.Pool.QueryRow(ctx, `SELECT payload FROM outbox WHERE event = $1 ORDER BY id LIMIT 1`, bus.EventSyntheticTransition).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := e.s.OnSyntheticTransition(ctx, raw); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.s.GetSynthetic(ctx, c, check.ID); got.Status != "up" {
		t.Fatalf("stale down rolled status back: %+v", got)
	}
	if incidents, _ := e.s.ListIncidents(ctx, c); len(incidents) != 0 {
		t.Fatalf("stale down opened an incident: %+v", incidents)
	}
}

func TestTransitionsOpenAndCloseIncidents(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	m, _ := e.s.CreateMonitor(ctx, c, service.MonitorInput{Name: ptr("Homepage"), Target: ptr("https://example.com")})

	down := transition(m, c.OrgID, 1, "pending", "down")
	for range 2 { // a redelivery changes nothing
		if err := e.s.OnTransition(ctx, down); err != nil {
			t.Fatal(err)
		}
	}
	incidents, _ := e.s.ListIncidents(ctx, c)
	if len(incidents) != 1 || incidents[0].Key != "INC-1" || incidents[0].Source != "monitor" || incidents[0].Status != "investigating" {
		t.Fatalf("incidents %+v", incidents)
	}
	got, _ := e.s.GetMonitor(ctx, c, m.ID)
	if got.Status != "down" || got.ConsecutiveFailures != 3 {
		t.Fatalf("status not materialized: %+v", got)
	}
	// An older transition arriving late doesn't roll the status back.
	if err := e.s.OnTransition(ctx, transition(m, c.OrgID, 0+1, "pending", "up")); err != nil {
		t.Fatal(err)
	}
	if err := e.s.OnTransition(ctx, transition(m, c.OrgID, 2, "down", "up")); err != nil {
		t.Fatal(err)
	}
	inc, _ := e.s.GetIncident(ctx, c, incidents[0].ID)
	if inc.Status != "resolved" || inc.ResolvedAt == nil {
		t.Fatalf("incident not closed: %+v", inc)
	}
	tl, _ := e.s.Timeline(ctx, c, inc.ID)
	if len(tl) != 2 {
		t.Fatalf("timeline %+v", tl)
	}
	pm, created, err := e.s.SavePostmortem(ctx, c, inc.ID, service.PostmortemInput{Author: "Ada", Impact: ptr("Down 5m"),
		RootCause: ptr("DNS"), ActionItems: []string{"Add a second resolver", " "}})
	if err != nil || !created || len(pm.ActionItems) != 1 || len(pm.Timeline) != 2 {
		t.Fatalf("postmortem: %v %+v", err, pm)
	}
	if got, err := e.s.GetPostmortem(ctx, c, inc.ID); err != nil || got.RootCause != "DNS" {
		t.Fatalf("postmortem read: %v", err)
	}
}

func TestDeliveriesDriveTheFeedAndChannelHealth(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	ch, err := e.s.CreateChannel(ctx, c, service.ChannelInput{Kind: "webhook", Target: "https://hooks.example.com/x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.CreateRule(ctx, c, service.RuleInput{Name: ptr("Down"), Signal: ptr("uptime"), Thresholds: &model.Thresholds{Crit: 1},
		Notify: &model.Notify{ChannelIDs: []string{ch.ID}}}); code(err) != "channel_unverified" {
		t.Fatalf("rule on an unverified channel: %v", err)
	}
	if _, err := e.s.VerifyChannel(ctx, c, ch.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.VerifyChannel(ctx, c, ch.ID); code(err) != "rate_limited" {
		t.Fatalf("second verify: %v", err)
	}
	deliver := func(kind, state string) {
		raw, _ := json.Marshal(map[string]any{"id": uuid.NewString(), "org_id": c.OrgID, "kind": kind, "channel_id": ch.ID, "state": state,
			"attempts": 4, "at": time.Now().UTC(), "sev": "sev1", "monitor_name": "Homepage", "message": "Homepage is down"})
		if err := e.s.OnDelivery(ctx, raw); err != nil {
			t.Fatal(err)
		}
	}
	deliver("verify", "delivered")
	got, _ := e.s.GetChannel(ctx, c, ch.ID)
	if got.Health != "verified" {
		t.Fatalf("verify: %+v", got)
	}
	for range 5 {
		deliver("alert", "failed")
	}
	got, _ = e.s.GetChannel(ctx, c, ch.ID)
	if got.Health != "degraded" || got.FailureNote == "" {
		t.Fatalf("five failures: %+v", got)
	}
	deliver("alert", "delivered")
	got, _ = e.s.GetChannel(ctx, c, ch.ID)
	if got.Health != "verified" {
		t.Fatalf("recovered: %+v", got)
	}
	feed, _ := e.s.AlertFeed(ctx, c)
	if len(feed) != 6 {
		t.Fatalf("feed has %d rows", len(feed))
	}
}

func TestEmailChannelVerificationCodeExpiryAttemptsAndConfirmation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	start := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	e.s.Now = func() time.Time { return start }

	newCode := func(target string) (*model.Channel, string) {
		t.Helper()
		ch, err := e.s.CreateChannel(ctx, c, service.ChannelInput{Kind: "email", Target: target})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.s.VerifyChannel(ctx, c, ch.ID); err != nil {
			t.Fatal(err)
		}
		var code string
		if err := e.db.AsSystem(ctx, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT payload->>'code' FROM outbox WHERE event = $1 ORDER BY id DESC LIMIT 1`, bus.EventVerifyRequested).Scan(&code)
		}); err != nil {
			t.Fatal(err)
		}
		if len(code) != 6 {
			t.Fatalf("verification code has length %d", len(code))
		}
		return ch, code
	}

	limited, limitedCode := newCode("limited@example.com")
	wrongCode := "000000"
	if limitedCode == wrongCode {
		wrongCode = "000001"
	}
	for i := 0; i < 2; i++ {
		if err := e.s.ConfirmEmailChannel(ctx, c, limited.ID, wrongCode); code(err) != "invalid_code" {
			t.Fatalf("wrong code attempt %d: %v", i+1, err)
		}
	}
	if err := e.s.ConfirmEmailChannel(ctx, c, limited.ID, wrongCode); code(err) != "attempts_exhausted" {
		t.Fatalf("third wrong code attempt: %v", err)
	}

	start = start.Add(13 * time.Minute)
	expiring, expiringCode := newCode("expiring@example.com")
	start = start.Add(15 * time.Minute)
	if err := e.s.ConfirmEmailChannel(ctx, c, expiring.ID, expiringCode); code(err) != "code_expired" {
		t.Fatalf("expired code: %v", err)
	}

	start = start.Add(13 * time.Minute)
	valid, validCode := newCode("valid@example.com")
	if err := e.s.ConfirmEmailChannel(ctx, c, valid.ID, validCode); err != nil {
		t.Fatalf("confirm valid code: %v", err)
	}
	got, err := e.s.GetChannel(ctx, c, valid.ID)
	if err != nil || got.Health != "verified" {
		t.Fatalf("confirmed email channel: err=%v channel=%+v", err, got)
	}

	// A consumed code cannot be replayed: the digest is cleared on confirm.
	if err := e.s.ConfirmEmailChannel(ctx, c, valid.ID, validCode); code(err) != "code_not_requested" {
		t.Fatalf("reused code after confirm: %v", err)
	}

	// A caller from another org gets a 404 and burns no attempts.
	other := e.withOrg(t, "grace@example.com", "Globex")
	pending, pendingCode := newCode("pending@example.com")
	for i := 0; i < 3; i++ {
		if err := e.s.ConfirmEmailChannel(ctx, other, pending.ID, pendingCode); code(err) != "not_found" {
			t.Fatalf("cross-org confirm %d: %v", i+1, err)
		}
	}
	var attempts int
	if err := e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT email_verification_attempts FROM channels WHERE id = $1`, pending.ID).Scan(&attempts)
	}); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 {
		t.Fatalf("cross-org confirms burned %d attempts", attempts)
	}
	if err := e.s.ConfirmEmailChannel(ctx, c, pending.ID, pendingCode); err != nil {
		t.Fatalf("owner confirm after cross-org attempt: %v", err)
	}
}

type sender struct {
	p    *bus.Producer
	sent []kgo.Message
	fail error         // Write answers with it when set
	pool *pgxpool.Pool // when set, a Write while a connection is held fails the test
	t    *testing.T
	// stall, when set, makes Write signal on entered and wait for stall to close.
	stall   chan struct{}
	entered chan struct{}
}

func TestWebhookChannelCreateAndRotateSecret(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")

	created, err := e.s.CreateChannel(ctx, c, service.ChannelInput{Kind: "webhook", Target: "https://hooks.example.com/x"})
	if err != nil {
		t.Fatal(err)
	}
	if created.SigningSecret == "" {
		t.Fatal("expected signing_secret on create")
	}

	got, err := e.s.GetChannel(ctx, c, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SigningSecret != "" {
		t.Fatalf("get leaked signing_secret: %q", got.SigningSecret)
	}

	list, err := e.s.ListChannels(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range list {
		if ch.SigningSecret != "" {
			t.Fatalf("list leaked signing_secret for %s", ch.ID)
		}
	}

	if _, err := e.s.InviteMember(ctx, c, "viewer@example.com", "viewer"); err != nil {
		t.Fatal(err)
	}
	viewer := e.signIn(t, "viewer@example.com")
	if _, err := e.s.RotateChannelSecret(ctx, viewer, created.ID); code(err) != "forbidden" {
		t.Fatalf("viewer rotate: %v", err)
	}

	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE channels SET health = 'verified', verified_once = true, verify_requested_at = now(), consecutive_failures = 3, failure_note = 'boom' WHERE id = $1`, created.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rotated, err := e.s.RotateChannelSecret(ctx, c, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.SigningSecret == "" {
		t.Fatal("expected signing_secret on rotate")
	}
	if rotated.SigningSecret == created.SigningSecret {
		t.Fatal("rotate returned same secret")
	}
	if rotated.Health != "unverified" {
		t.Fatalf("rotate should reset verification: health=%q", rotated.Health)
	}
	var stored string
	var health string
	var verifiedOnce bool
	var verifyRequestedAt *time.Time
	if err := e.db.AsOrg(ctx, c.OrgID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT secret, health, verified_once, verify_requested_at FROM channels WHERE id = $1`, created.ID).
			Scan(&stored, &health, &verifiedOnce, &verifyRequestedAt)
	}); err != nil {
		t.Fatal(err)
	}
	if stored != rotated.SigningSecret {
		t.Fatalf("stored secret not rotated: got %q want %q", stored, rotated.SigningSecret)
	}
	if stored == created.SigningSecret {
		t.Fatal("stored secret unchanged after rotate")
	}
	if health != "unverified" || verifiedOnce || verifyRequestedAt != nil {
		t.Fatalf("rotate should clear verification state: health=%q verified_once=%v verify_requested_at=%v", health, verifiedOnce, verifyRequestedAt)
	}

	supplied, err := e.s.CreateChannel(ctx, c, service.ChannelInput{Kind: "webhook", Target: "https://hooks.example.com/supplied", Secret: "caller-supplied-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if supplied.SigningSecret != "caller-supplied-secret" {
		t.Fatalf("caller-supplied secret not returned once: %q", supplied.SigningSecret)
	}

	email, err := e.s.CreateChannel(ctx, c, service.ChannelInput{Kind: "email", Target: "ops@example.com", Secret: "should-not-leak"})
	if err != nil {
		t.Fatal(err)
	}
	if email.SigningSecret != "" {
		t.Fatalf("email channel should not return signing_secret: %q", email.SigningSecret)
	}
	if _, err := e.s.RotateChannelSecret(ctx, c, email.ID); code(err) != "bad_shape" {
		t.Fatalf("rotate email: %v", err)
	}
	if _, err := e.s.RotateChannelSecret(ctx, c, "00000000-0000-0000-0000-000000000000"); code(err) != "not_found" {
		t.Fatalf("rotate missing: %v", err)
	}

	other := e.withOrg(t, "other@example.com", "Other")
	if _, err := e.s.RotateChannelSecret(ctx, other, created.ID); code(err) != "not_found" {
		t.Fatalf("cross-org rotate: %v", err)
	}
}

func (s *sender) Message(ctx context.Context, event, key, requestID string, data json.RawMessage) (kgo.Message, error) {
	return s.p.Message(ctx, event, key, requestID, data)
}

func (s *sender) Write(_ context.Context, msgs ...kgo.Message) error {
	if s.pool != nil && s.pool.Stat().AcquiredConns() != 0 {
		s.t.Errorf("kafka write while %d pooled connection(s) are held", s.pool.Stat().AcquiredConns())
	}
	if s.stall != nil {
		s.entered <- struct{}{}
		<-s.stall
	}
	if s.fail != nil {
		return s.fail
	}
	s.sent = append(s.sent, msgs...)
	return nil
}

func TestOutboxPublishesValidMessagesAndSnapshots(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	key, err := e.s.CreateKey(ctx, c, service.KeyInput{Kind: "ingestion_token", Name: "prod", Scope: "otlp"})
	if err != nil || !strings.HasPrefix(key.Key, "uk_live_") {
		t.Fatalf("key: %v %+v", err, key)
	}
	m, _ := e.s.CreateMonitor(ctx, c, service.MonitorInput{Name: ptr("Homepage"), Target: ptr("https://example.com")})
	_ = e.db.AsSystem(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE monitors SET next_run_at = now() - interval '1 second'`)
		return err
	})
	if err := e.s.RunChecks(ctx); err != nil {
		t.Fatal(err)
	}
	contract, err := bus.LoadContract()
	if err != nil {
		t.Fatal(err)
	}
	producer, _ := bus.NewProducer(bus.Config{Brokers: []string{"localhost:1"}}, contract, e.blobs)
	snd := &sender{p: producer}
	pub := &outbox.Publisher{DB: e.db, Producer: snd, Store: e.blobs, Interval: time.Second, Now: time.Now}
	for {
		n, err := pub.PublishBatch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	events := map[string]int{}
	for _, msg := range snd.sent {
		var env bus.Envelope
		_ = json.Unmarshal(msg.Value, &env)
		events[env.Type]++
		if env.DataRef == nil {
			t.Fatalf("%s went inline", env.Type)
		}
	}
	if events[bus.EventSyntheticResult] != 2 || events[bus.EventConfigChanged] == 0 {
		t.Fatalf("published %v", events)
	}
	keys, _, err := snapshot.Read[snapshot.IngestKey](ctx, e.blobs, snapshot.KindIngestKeys)
	if err != nil || len(keys) != 1 || keys[0].Hash != service.HashKey(key.Key) || keys[0].OrgID != c.OrgID {
		t.Fatalf("ingest key snapshot: %v %+v", err, keys)
	}
	mons, _, _ := snapshot.Read[snapshot.Monitor](ctx, e.blobs, snapshot.KindMonitors)
	if len(mons) != 1 || mons[0].ID != m.ID || mons[0].MinFailingRegions != 2 {
		t.Fatalf("monitor snapshot %+v", mons)
	}
	// Rotation keeps the old hash for 24 h; revocation drops the key.
	rotated, _ := e.s.RotateKey(ctx, c, key.ID)
	if rotated.Status != "rotation_grace" || rotated.Key == key.Key {
		t.Fatalf("rotate %+v", rotated)
	}
	if err := e.s.RevokeKey(ctx, c, key.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.s.RevokeKey(ctx, c, key.ID); code(err) != "already_revoked" {
		t.Fatalf("double revoke: %v", err)
	}
}

func TestPublicStatusPage(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.withOrg(t, "ada@example.com", "Acme")
	m, _ := e.s.CreateMonitor(ctx, c, service.MonitorInput{Name: ptr("API"), Target: ptr("https://api.example.com")})
	if _, err := e.s.SaveStatusPage(ctx, c, model.StatusPageConfig{Name: "Acme status", Slug: "Bad Slug"}); code(err) != "invalid_slug" {
		t.Fatalf("slug: %v", err)
	}
	if _, err := e.s.SaveStatusPage(ctx, c, model.StatusPageConfig{Name: "Acme status", Slug: "acme",
		Components: []model.StatusComponentConfig{{ID: "draft_1", Name: "API", MonitorID: &m.ID}}}); err != nil {
		t.Fatal(err)
	}
	other := e.withOrg(t, "bob@example.com", "Bobco")
	if _, err := e.s.SaveStatusPage(ctx, other, model.StatusPageConfig{Name: "Bob", Slug: "acme"}); code(err) != "slug_taken" {
		t.Fatalf("slug taken: %v", err)
	}
	_ = e.s.OnTransition(ctx, transition(m, c.OrgID, 1, "pending", "down"))
	page, err := e.s.PublicStatusPage(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if page.Overall != "major_outage" || len(page.Components) != 1 || page.Components[0].UptimePct == nil || len(page.Incidents) != 1 {
		t.Fatalf("page %+v", page)
	}
	if _, err := e.s.PublicStatusPage(ctx, "nope"); code(err) != "not_found" {
		t.Fatalf("unknown slug: %v", err)
	}
}

func authUser(email string) auth.User {
	return auth.User{Email: email, Name: strings.Split(email, "@")[0]}
}
