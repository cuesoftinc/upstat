package migrations

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cuesoftinc/upstat/api/common/pkg/testenv"
)

func TestStatementsSplitOnTerminators(t *testing.T) {
	got := Statements("-- comment\nCREATE TABLE a (x UInt8)\nENGINE = Memory;\n\nSELECT 1;\n")
	if len(got) != 2 || !strings.HasPrefix(got[0], "CREATE TABLE a") || got[1] != "SELECT 1" {
		t.Fatalf("statements = %q", got)
	}
}

// TestClickHouseApplies runs the telemetry migrations against a real
// ClickHouse (CLICKHOUSE_TEST_URL, e.g. http://localhost:8123/?database=upstat)
// twice: the second pass re-checks ClickHouse's own ledger and is a no-op.
func TestClickHouseApplies(t *testing.T) {
	url := testenv.Require(t, "CLICKHOUSE_TEST_URL")
	ch := &ClickHouse{URL: url, User: os.Getenv("CLICKHOUSE_TEST_USER"), Password: os.Getenv("CLICKHOUSE_TEST_PASSWORD")}
	for range 2 {
		pending, err := pendingClickHouse(context.Background(), &fakeLedger{}, ch)
		if err != nil {
			t.Fatal(err)
		}
		if err := ch.applyPending(context.Background(), pending, func(string) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCheckDedupRebuildCollapsesResends is the real-ClickHouse smoke for the
// one-way 0004 rebuild (audit B-R2): a duplicate batch in the old MergeTree
// must collapse to one row under FINAL and recompute the daily rollup. It
// runs in a throwaway database so the dev/test ClickHouse data is untouched.
func TestCheckDedupRebuildCollapsesResends(t *testing.T) {
	base := testenv.Require(t, "CLICKHOUSE_TEST_URL")
	ctx := context.Background()
	db := fmt.Sprintf("upstat_dedup_smoke_%d", rand.Int63())
	ch := &ClickHouse{URL: base, User: os.Getenv("CLICKHOUSE_TEST_USER"), Password: os.Getenv("CLICKHOUSE_TEST_PASSWORD")}
	ch.defaults()
	if err := ch.exec(ctx, `CREATE DATABASE `+db); err != nil {
		t.Fatalf("create smoke database: %v", err)
	}
	t.Cleanup(func() { _ = ch.exec(context.Background(), `DROP DATABASE IF EXISTS `+db) })
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("database", db)
	u.RawQuery = q.Encode()
	ch.URL = u.String()

	apply := func(name string) {
		t.Helper()
		raw, err := files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, stmt := range Statements(string(raw)) {
			if err := ch.exec(ctx, stmt); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
	}
	apply("clickhouse/0001_telemetry.sql")
	// Same (org, monitor, tick, region), two checked_at values: the re-sent
	// row must win under ReplacingMergeTree(checked_at).
	insert := `INSERT INTO check_results
		(org_id, monitor_id, tick_id, region, scheduled_at, checked_at, ok, cause, status_code,
		 dns_ms, connect_ms, tls_ms, ttfb_ms, total_ms, cert_not_after)
		VALUES ('org', 'mon', 'tick', 'region', '2026-12-16 10:00:00', '2026-12-16 10:00:10', 0, '', 200,
		        1, 1, 1, 1, 1, NULL),
		       ('org', 'mon', 'tick', 'region', '2026-12-16 10:00:00', '2026-12-16 10:00:20', 1, '', 200,
		        1, 1, 1, 1, 1, NULL)`
	if err := ch.exec(ctx, insert); err != nil {
		t.Fatalf("insert duplicate batch: %v", err)
	}
	before, err := ch.query(ctx, `SELECT count() FROM check_results`)
	if err != nil || strings.TrimSpace(before) != "2" {
		t.Fatalf("pre-migration rows = %q (err %v), want 2", strings.TrimSpace(before), err)
	}
	apply("clickhouse/0004_check_results_dedup.sql")

	assertCounts := func(want string) {
		t.Helper()
		for _, tc := range []struct{ query, want string }{
			{`SELECT count(), sum(ok) FROM check_results FINAL`, want},
			{`SELECT count(), sum(ok) FROM check_uptime_daily FINAL`, want},
			{`SELECT count() FROM system.tables WHERE database = currentDatabase() AND name LIKE '%_legacy'`, "0"},
		} {
			got, err := ch.query(ctx, tc.query)
			if err != nil {
				t.Fatalf("%s: %v", tc.query, err)
			}
			if strings.TrimSpace(got) != tc.want {
				t.Fatalf("%s = %q, want %q", tc.query, strings.TrimSpace(got), tc.want)
			}
		}
	}
	assertCounts("1\t1")

	// A re-send after the rebuild must not inflate either history: the daily
	// rollup is a ReplacingMergeTree too, not an insert-triggered sum.
	resend := `INSERT INTO check_results
		(org_id, monitor_id, tick_id, region, scheduled_at, checked_at, ok, cause, status_code,
		 dns_ms, connect_ms, tls_ms, ttfb_ms, total_ms, cert_not_after)
		VALUES ('org', 'mon', 'tick', 'region', '2026-12-16 10:00:00', '2026-12-16 10:00:20', 1, '', 200,
		        1, 1, 1, 1, 1, NULL)`
	if err := ch.exec(ctx, resend); err != nil {
		t.Fatalf("re-send after migration: %v", err)
	}
	assertCounts("1\t1")
}

// tenantTables lists the tables the ClickHouse migrations give an org_id
// column: those created with one, and those that gain one later.
func tenantTables(t *testing.T) []string {
	t.Helper()
	create := regexp.MustCompile(`(?s)CREATE TABLE IF NOT EXISTS (\w+)\s*\((.*?)\n\)\s*\nENGINE`)
	add := regexp.MustCompile(`ALTER TABLE (\w+) ADD COLUMN IF NOT EXISTS org_id`)
	names, err := sorted("clickhouse")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, name := range names {
		raw, err := files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range create.FindAllStringSubmatch(string(raw), -1) {
			if strings.Contains(m[2], "org_id") {
				out = append(out, m[1])
			}
		}
		for _, m := range add.FindAllStringSubmatch(string(raw), -1) {
			out = append(out, m[1])
		}
	}
	return out
}

func TestEveryTenantTableHasARowPolicy(t *testing.T) {
	tables := tenantTables(t)
	if len(tables) < 16 {
		t.Fatalf("found %d tenant tables, want at least 16: %v", len(tables), tables)
	}
	raw, err := files.ReadFile("clickhouse/0003_row_policies.sql")
	if err != nil {
		t.Fatal(err)
	}
	policy := string(raw)
	for _, table := range tables {
		if !regexp.MustCompile(`[\s,]` + table + `[\s,]`).MatchString(policy) {
			t.Errorf("table %s has an org_id column and no row policy", table)
		}
	}
	for _, want := range []string{"USING org_id = getSetting('SQL_upstat_org')", "TO " + queryUserToken} {
		if !strings.Contains(policy, want) {
			t.Errorf("policy lacks %q", want)
		}
	}
}

// fakeClickHouse records every statement and answers the migration runner's
// own lookups. counts optionally reports a schema_migration count per
// version, for the already-applied backfill branch; unset means "0".
type fakeClickHouse struct {
	mu         sync.Mutex
	statements []string
	userCount  string
	counts     map[string]string
}

func (f *fakeClickHouse) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	stmt := strings.TrimSpace(string(body))
	f.mu.Lock()
	f.statements = append(f.statements, stmt)
	f.mu.Unlock()
	switch {
	case strings.HasPrefix(stmt, "SELECT count() FROM schema_migration"):
		n := "0"
		for version, count := range f.counts {
			if strings.Contains(stmt, "'"+version+"'") {
				n = count
			}
		}
		_, _ = w.Write([]byte(n + "\n"))
	case strings.HasPrefix(stmt, "SELECT count() FROM system.users"):
		_, _ = w.Write([]byte(f.userCount + "\n"))
	}
}

func (f *fakeClickHouse) saw(substr string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.statements {
		if strings.Contains(s, substr) {
			return true
		}
	}
	return false
}

func (f *fakeClickHouse) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.statements)
}

func (f *fakeClickHouse) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statements = nil
}

// fakeLedger is an in-memory schema_migration ledger standing in for Postgres.
type fakeLedger struct {
	mu   sync.Mutex
	done map[string]bool
}

func (l *fakeLedger) applied(_ context.Context, version string, applied *bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	*applied = l.done[version]
	return nil
}

func (l *fakeLedger) record(_ context.Context, version string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done == nil {
		l.done = map[string]bool{}
	}
	l.done[version] = true
	return nil
}

func (l *fakeLedger) has(version string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.done[version]
}

func startApply(t *testing.T, ledger *fakeLedger, ch *ClickHouse) error {
	t.Helper()
	pending, err := pendingClickHouse(context.Background(), ledger, ch)
	if err != nil {
		return err
	}
	if len(pending) == 0 {
		return nil
	}
	return ch.applyPending(context.Background(), pending, func(name string) error {
		return ledger.record(context.Background(), name)
	})
}

func TestRowPoliciesBindToTheQueryUser(t *testing.T) {
	fake := &fakeClickHouse{userCount: "1"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ledger := &fakeLedger{}
	if err := startApply(t, ledger, &ClickHouse{URL: srv.URL, QueryUser: "query_ro"}); err != nil {
		t.Fatal(err)
	}
	if !fake.saw("CREATE ROW POLICY IF NOT EXISTS org ON otel_logs") || !fake.saw("TO query_ro") || fake.saw(queryUserToken) {
		t.Fatalf("the policy was not applied for query_ro: %q", fake.statements)
	}
	if !fake.saw("INSERT INTO schema_migration (version) VALUES ('clickhouse/0003_row_policies.sql')") {
		t.Fatal("0003 was not recorded")
	}
	if !ledger.has("clickhouse/0003_row_policies.sql") {
		t.Fatal("0003 was not recorded in the postgres ledger")
	}
}

func TestRowPoliciesFailClosedWhenTheUserIsMissing(t *testing.T) {
	fake := &fakeClickHouse{userCount: "0"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ledger := &fakeLedger{}
	err := startApply(t, ledger, &ClickHouse{URL: srv.URL, QueryUser: "query_ro"})
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("err = %v, want a missing-user error", err)
	}
	if fake.saw("CREATE ROW POLICY") || fake.saw("'clickhouse/0003_row_policies.sql')") {
		t.Fatal("a policy was applied or recorded for a user that does not exist")
	}
	if ledger.has("clickhouse/0003_row_policies.sql") {
		t.Fatal("0003 was recorded in postgres for a user that does not exist")
	}
}

func TestRowPoliciesWaitForAQueryUser(t *testing.T) {
	fake := &fakeClickHouse{userCount: "1"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ledger := &fakeLedger{}
	if err := startApply(t, ledger, &ClickHouse{URL: srv.URL}); err != nil {
		t.Fatal(err)
	}
	if fake.saw("CREATE ROW POLICY") || fake.saw("'clickhouse/0003_row_policies.sql')") {
		t.Fatal("without a query user the policy file must be left unapplied and unrecorded")
	}
	if ledger.has("clickhouse/0003_row_policies.sql") {
		t.Fatal("0003 was recorded in postgres without a query user")
	}
	// Only 0003 was deferred: 0001 and 0002 still apply, and the next start with
	// a query user must still be able to apply 0003.
	if !ledger.has("clickhouse/0001_telemetry.sql") || !ledger.has("clickhouse/0002_tenancy.sql") {
		t.Fatalf("ledger = %v; want 0001 and 0002 recorded", ledger.done)
	}
	fake.reset()
	if err := startApply(t, ledger, &ClickHouse{URL: srv.URL, QueryUser: "query_ro"}); err != nil {
		t.Fatal(err)
	}
	if !fake.saw("CREATE ROW POLICY IF NOT EXISTS org ON otel_logs") || !ledger.has("clickhouse/0003_row_policies.sql") {
		t.Fatalf("the deferred 0003 did not apply on the next start: statements=%q ledger=%v", fake.statements, ledger.done)
	}
}

func TestQueryUserMustBeAPlainName(t *testing.T) {
	fake := &fakeClickHouse{userCount: "1"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	if err := startApply(t, &fakeLedger{}, &ClickHouse{URL: srv.URL, QueryUser: "ro; DROP TABLE x"}); err == nil {
		t.Fatal("an unsafe user name must be refused")
	}
}

// #518: count payloads are parsed as integers; anything else errors instead
// of being treated as "already applied".
func TestCountOf(t *testing.T) {
	cases := []struct {
		payload string
		want    int
		ok      bool
	}{
		{"0\n", 0, true},
		{"1\n", 1, true},
		{" 42 ", 42, true},
		{"", 0, false},
		{"garbage", 0, false},
		{"1.5", 0, false},
	}
	for _, c := range cases {
		got, err := countOf(c.payload)
		if c.ok && (err != nil || got != c.want) {
			t.Errorf("countOf(%q) = %d, %v; want %d, nil", c.payload, got, err, c.want)
		}
		if !c.ok && err == nil {
			t.Errorf("countOf(%q) = %d, nil; want an error", c.payload, got)
		}
	}
}

func TestGarbageCountFailsInsteadOfBackfilling(t *testing.T) {
	fake := &fakeClickHouse{userCount: "1", counts: map[string]string{"clickhouse/0001_telemetry.sql": "garbage"}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ledger := &fakeLedger{}
	err := startApply(t, ledger, &ClickHouse{URL: srv.URL, QueryUser: "query_ro"})
	if err == nil || !strings.Contains(err.Error(), "counting applied rows") {
		t.Fatalf("err = %v; want a count-parse error", err)
	}
	if ledger.has("clickhouse/0001_telemetry.sql") {
		t.Fatal("a garbage count was recorded in postgres as applied")
	}
}

// #518: an unsafe query-user name is rejected before any ClickHouse call, on
// both the production replica path (startApply -> applyPending) and compat Apply.
func TestUnsafeQueryUserFailsBeforeAnyClickHouseCall(t *testing.T) {
	fake := &fakeClickHouse{userCount: "1"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	if err := startApply(t, &fakeLedger{}, &ClickHouse{URL: srv.URL, QueryUser: "ro; DROP TABLE x"}); err == nil {
		t.Fatal("startApply: an unsafe user name must be refused")
	}
	if err := (ClickHouse{URL: srv.URL, QueryUser: "ro; DROP TABLE x"}).Apply(context.Background()); err == nil {
		t.Fatal("compat Apply: an unsafe user name must be refused")
	}
	if got := fake.calls(); got != 0 {
		t.Fatalf("unsafe query user made %d ClickHouse calls; want 0", got)
	}
}

func TestNoClickHouseCallWhenStoredSchemaIsCurrent(t *testing.T) {
	fake := &fakeClickHouse{userCount: "1"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ch := &ClickHouse{URL: srv.URL, QueryUser: "query_ro"}
	ledger := &fakeLedger{}
	if err := startApply(t, ledger, ch); err != nil {
		t.Fatal(err)
	}
	first := fake.calls()
	if first == 0 {
		t.Fatal("first start made no ClickHouse calls; want the pending migrations applied")
	}

	// #401: with the stored version current, a cold start makes no ClickHouse
	// call at all, so it cannot wait for an idle ClickHouse to wake.
	fake.reset()
	if err := startApply(t, ledger, ch); err != nil {
		t.Fatal(err)
	}
	if got := fake.calls(); got != 0 {
		t.Fatalf("second start made %d ClickHouse calls; want 0 when the stored schema is current", got)
	}
}

func TestDeferredRowPolicyDoesNotWakeClickHouse(t *testing.T) {
	fake := &fakeClickHouse{userCount: "1"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	// 0001, 0002 and 0004 are recorded; only the query-user file is pending,
	// and no query user is configured on this start.
	ledger := &fakeLedger{done: map[string]bool{
		"clickhouse/0001_telemetry.sql":           true,
		"clickhouse/0002_tenancy.sql":             true,
		"clickhouse/0004_check_results_dedup.sql": true,
	}}
	if err := startApply(t, ledger, &ClickHouse{URL: srv.URL}); err != nil {
		t.Fatal(err)
	}
	if got := fake.calls(); got != 0 {
		t.Fatalf("start made %d ClickHouse calls; want 0 when only the deferred policy is pending", got)
	}
}

func TestClickHouseAlreadyAppliedBackfillsPostgres(t *testing.T) {
	versions := []string{
		"clickhouse/0001_telemetry.sql",
		"clickhouse/0002_tenancy.sql",
		"clickhouse/0003_row_policies.sql",
		"clickhouse/0004_check_results_dedup.sql",
	}
	counts := map[string]string{}
	for _, v := range versions {
		counts[v] = "1"
	}
	fake := &fakeClickHouse{userCount: "1", counts: counts}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	// ClickHouse already has every file (count>0) but Postgres does not: the
	// first start after #401 deploys. DDL must be skipped, yet each file must
	// still be recorded in Postgres (the backfill).
	ledger := &fakeLedger{}
	if err := startApply(t, ledger, &ClickHouse{URL: srv.URL, QueryUser: "query_ro"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range versions {
		if !ledger.has(name) {
			t.Errorf("%s was not backfilled into the postgres ledger", name)
		}
	}
	if fake.saw("CREATE TABLE IF NOT EXISTS otel_logs") || fake.saw("CREATE ROW POLICY") || fake.saw("ALTER TABLE") {
		t.Fatalf("DDL ran for already-applied migrations: %q", fake.statements)
	}
	if fake.saw("INSERT INTO schema_migration (version) VALUES ('clickhouse/") {
		t.Fatalf("backfill re-inserted into the clickhouse ledger: %q", fake.statements)
	}
	if !fake.saw("CREATE TABLE IF NOT EXISTS schema_migration") {
		t.Fatalf("the clickhouse ledger table was not ensured: %q", fake.statements)
	}
}

type wakingClickHouse struct {
	fake  *fakeClickHouse
	mu    sync.Mutex
	fails int
}

func (w *wakingClickHouse) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	asleep := w.fails > 0
	if asleep {
		w.fails--
	}
	w.mu.Unlock()
	if asleep {
		rw.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.fake.ServeHTTP(rw, r)
}

func TestApplyWaitsForAnIdleServiceToWake(t *testing.T) {
	waking := &wakingClickHouse{fake: &fakeClickHouse{userCount: "1"}, fails: 3}
	srv := httptest.NewServer(waking)
	defer srv.Close()
	ch := &ClickHouse{URL: srv.URL, QueryUser: "query_ro", WakeWait: 2 * time.Second, RetryEvery: 10 * time.Millisecond}
	if err := startApply(t, &fakeLedger{}, ch); err != nil {
		t.Fatalf("apply after wake: %v", err)
	}
	if !waking.fake.saw("CREATE TABLE IF NOT EXISTS schema_migration") {
		t.Fatal("migrations did not run after the service woke")
	}
}

// TestApplyClickHouseSkipsClickHouseWhenCurrent exercises the production
// ApplyClickHouse entry point (real Postgres ledger + advisory lock) against
// a fake ClickHouse: the second call must make no ClickHouse call at all.
func TestApplyClickHouseSkipsClickHouseWhenCurrent(t *testing.T) {
	admin := testenv.Require(t, "TEST_DATABASE_URL")
	ctx := context.Background()
	root, err := pgxpool.New(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	name := fmt.Sprintf("upstat_test_%d", rand.Int63())
	// Same bootstrap as service_test.go's newEnv: the migrations run as the
	// non-superuser app role that owns the database, as in production, so
	// permission errors are not masked by superuser rights.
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
	if url == admin {
		url = strings.Replace(admin, "/postgres", "/"+name, 1)
	}
	if url == admin {
		t.Fatalf("TEST_DATABASE_URL %q has no /postgres database to replace", admin)
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}

	fake := &fakeClickHouse{userCount: "1"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ch := &ClickHouse{URL: srv.URL, QueryUser: "query_ro"}
	pending, err := ApplyClickHouse(ctx, pool, ch)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) == 0 {
		t.Fatal("first ApplyClickHouse returned no pending migrations")
	}
	if fake.calls() == 0 {
		t.Fatal("first ApplyClickHouse made no ClickHouse calls")
	}
	var current int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migration WHERE version LIKE 'clickhouse/%'`).Scan(&current); err != nil {
		t.Fatal(err)
	}
	if current != len(pending) {
		t.Fatalf("postgres recorded %d clickhouse migrations; want %d", current, len(pending))
	}

	fake.reset()
	pending, err = ApplyClickHouse(ctx, pool, ch)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("second ApplyClickHouse pending = %v; want none", pending)
	}
	if got := fake.calls(); got != 0 {
		t.Fatalf("second ApplyClickHouse made %d ClickHouse calls; want 0", got)
	}

	// S1: a start without a query user, with only the row-policy file pending,
	// must make no ClickHouse call through the production entry point.
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migration WHERE version = 'clickhouse/0003_row_policies.sql'`); err != nil {
		t.Fatal(err)
	}
	fake.reset()
	pending, err = ApplyClickHouse(ctx, pool, &ClickHouse{URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("deferred-only pending = %v; want none", pending)
	}
	if got := fake.calls(); got != 0 {
		t.Fatalf("deferred-only call made %d ClickHouse calls; want 0", got)
	}

	// S1: with a query user and ClickHouse already holding every file
	// (count>0), DDL is skipped but Postgres is backfilled.
	fake.counts = map[string]string{
		"clickhouse/0001_telemetry.sql":           "1",
		"clickhouse/0002_tenancy.sql":             "1",
		"clickhouse/0003_row_policies.sql":        "1",
		"clickhouse/0004_check_results_dedup.sql": "1",
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migration WHERE version LIKE 'clickhouse/%'`); err != nil {
		t.Fatal(err)
	}
	fake.reset()
	pending, err = ApplyClickHouse(ctx, pool, ch)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) == 0 {
		t.Fatal("backfill call returned no pending migrations")
	}
	if fake.saw("CREATE TABLE IF NOT EXISTS otel_logs") || fake.saw("CREATE ROW POLICY") || fake.saw("ALTER TABLE") {
		t.Fatalf("backfill ran DDL for already-applied migrations: %q", fake.statements)
	}
	if fake.saw("INSERT INTO schema_migration (version) VALUES ('clickhouse/") {
		t.Fatalf("backfill re-inserted into the clickhouse ledger: %q", fake.statements)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migration WHERE version LIKE 'clickhouse/%'`).Scan(&current); err != nil {
		t.Fatal(err)
	}
	if current != len(pending) {
		t.Fatalf("backfill recorded %d clickhouse migrations in postgres; want %d", current, len(pending))
	}
}

// TestCompatApplyDefersRowPoliciesWithoutQueryUser guards audit B1: the
// exported compatibility Apply (used by api/query test setup with no query
// user and no Postgres pool) must defer the row-policy file with a warning,
// not fail closed in requireUser.
func TestCompatApplyDefersRowPoliciesWithoutQueryUser(t *testing.T) {
	fake := &fakeClickHouse{userCount: "1"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	if err := (ClickHouse{URL: srv.URL}).Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fake.saw("CREATE ROW POLICY") || fake.saw("'clickhouse/0003_row_policies.sql')") {
		t.Fatal("compat Apply applied or recorded 0003 without a query user")
	}
	if !fake.saw("CREATE TABLE IF NOT EXISTS otel_logs") {
		t.Fatalf("compat Apply did not apply 0001: %q", fake.statements)
	}
}

func TestApplyGivesUpWhenTheServiceNeverWakes(t *testing.T) {
	waking := &wakingClickHouse{fake: &fakeClickHouse{userCount: "1"}, fails: 1 << 30}
	srv := httptest.NewServer(waking)
	defer srv.Close()
	ch := &ClickHouse{URL: srv.URL, QueryUser: "query_ro", WakeWait: 100 * time.Millisecond, RetryEvery: 10 * time.Millisecond}
	start := time.Now()
	if err := startApply(t, &fakeLedger{}, ch); err == nil || !strings.Contains(err.Error(), "not awake") {
		t.Fatalf("want a not-awake error, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the wake wait overran its bound")
	}
}
