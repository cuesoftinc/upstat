package migrations

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"os"
	"regexp"
	"slices"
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
// ClickHouse (CLICKHOUSE_TEST_URL, e.g. http://localhost:8123/) in a
// throwaway database, in three passes with two ledgers: an empty ledger
// applies the files and records them in both ledgers; a second empty ledger
// runs against ClickHouse's own schema_migration, which marks the files
// applied, so Postgres is backfilled without a second ClickHouse ledger row;
// the first ledger is now current, so the third pass short-circuits with
// nothing pending and the ledgers unchanged.
func TestClickHouseApplies(t *testing.T) {
	base := testenv.Require(t, "CLICKHOUSE_TEST_URL")
	user, pass := os.Getenv("CLICKHOUSE_TEST_USER"), os.Getenv("CLICKHOUSE_TEST_PASSWORD")
	ctx := context.Background()
	u, err := neturl.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	db := fmt.Sprintf("upstat_test_%d", rand.Int63())
	adminURL := *u
	adminQuery := adminURL.Query()
	adminQuery.Del("database")
	adminURL.RawQuery = adminQuery.Encode()
	admin := &ClickHouse{URL: adminURL.String(), User: user, Password: pass}
	admin.defaults()
	if err := admin.exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := admin.exec(context.Background(), "DROP DATABASE IF EXISTS "+db); err != nil {
			t.Logf("dropping throwaway database %s: %v", db, err)
		}
	})
	dbURL := *u
	dbQuery := dbURL.Query()
	dbQuery.Set("database", db)
	dbURL.RawQuery = dbQuery.Encode()
	ch := &ClickHouse{URL: dbURL.String(), User: user, Password: pass}
	ch.defaults()

	first := &fakeLedger{}
	applied := []string{"clickhouse/0001_telemetry.sql", "clickhouse/0002_tenancy.sql"}
	deferred := "clickhouse/0003_row_policies.sql"
	for i, l := range []*fakeLedger{first, &fakeLedger{}, first} {
		pending, err := applyClickHouse(ctx, l, ch)
		if err != nil {
			t.Fatalf("pass %d: %v", i+1, err)
		}
		if i == 2 {
			if len(pending) != 0 {
				t.Fatalf("pass 3 pending = %v; want none when the ledger is current", pending)
			}
		} else if !slices.Equal(pending, applied) {
			t.Fatalf("pass %d pending = %v; want %v", i+1, pending, applied)
		}
		for _, name := range applied {
			if !l.has(name) {
				t.Errorf("pass %d: %s was not recorded in the postgres ledger", i+1, name)
			}
		}
		if l.has(deferred) {
			t.Errorf("pass %d: %s was recorded without a query user", i+1, deferred)
		}
		assertClickHouseLedger(t, ctx, ch, applied, deferred)
	}
}

// assertClickHouseLedger checks ClickHouse's own ledger has exactly one row
// per applied file and none for the deferred row-policy file. The ledger
// engine does not dedupe, so a count of 2 would mean a duplicate insert.
func assertClickHouseLedger(t *testing.T, ctx context.Context, ch *ClickHouse, applied []string, deferred string) {
	t.Helper()
	want := make(map[string]int, len(applied)+1)
	for _, name := range applied {
		want[name] = 1
	}
	want[deferred] = 0
	for name, n := range want {
		got, err := ch.query(ctx, fmt.Sprintf(`SELECT count() FROM schema_migration WHERE version = '%s'`, name))
		if err != nil {
			t.Fatal(err)
		}
		count, err := countOf(got)
		if err != nil {
			t.Fatal(err)
		}
		if count != n {
			t.Errorf("clickhouse ledger has %d rows for %s; want %d", count, name, n)
		}
	}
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
	count := f.countsLocked(stmt)
	userCount := f.userCount
	f.mu.Unlock()
	switch {
	case strings.HasPrefix(stmt, "SELECT count() FROM schema_migration"):
		_, _ = w.Write([]byte(count + "\n"))
	case strings.HasPrefix(stmt, "SELECT count() FROM system.users"):
		_, _ = w.Write([]byte(userCount + "\n"))
	}
}

func (f *fakeClickHouse) countsLocked(stmt string) string {
	n := "0"
	for version, count := range f.counts {
		if strings.Contains(stmt, "'"+version+"'") {
			n = count
		}
	}
	return n
}

func (f *fakeClickHouse) setCounts(counts map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counts = counts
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
	_, err := applyClickHouse(context.Background(), ledger, ch)
	return err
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
	// 0001 and 0002 are recorded; only the query-user file is pending, and no
	// query user is configured on this start.
	ledger := &fakeLedger{done: map[string]bool{
		"clickhouse/0001_telemetry.sql": true,
		"clickhouse/0002_tenancy.sql":   true,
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
	adminURL, err := neturl.Parse(admin)
	if err != nil {
		t.Fatalf("TEST_DATABASE_URL %q: %v", admin, err)
	}
	if adminURL.Path != "/postgres" {
		t.Fatalf("TEST_DATABASE_URL %q must name the /postgres database, got %q", admin, adminURL.Path)
	}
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
		`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'upstat_app') THEN BEGIN CREATE ROLE upstat_app LOGIN PASSWORD 'app'; EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL; END; END IF; END $$`,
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
	appURL := *adminURL
	appURL.User = neturl.UserPassword("upstat_app", "app")
	appURL.Path = "/" + name
	pool, err := pgxpool.New(ctx, appURL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var currentDB, currentUser string
	if err := pool.QueryRow(ctx, `SELECT current_database()::text, current_user::text`).Scan(&currentDB, &currentUser); err != nil {
		t.Fatal(err)
	}
	if currentDB != name || currentUser != "upstat_app" {
		t.Fatalf("connected to database %q as %q; want %q as upstat_app", currentDB, currentUser, name)
	}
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
	fake.setCounts(map[string]string{
		"clickhouse/0001_telemetry.sql":    "1",
		"clickhouse/0002_tenancy.sql":      "1",
		"clickhouse/0003_row_policies.sql": "1",
	})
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
