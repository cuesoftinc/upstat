// Package migrations embeds the forward-only migrations of both stores Go
// owns (D3): postgres/ (the control plane) and clickhouse/ (the telemetry
// plane). Each runs in file-name order, once.
package migrations

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed postgres/*.sql clickhouse/*.sql
var files embed.FS

// lockID is an arbitrary constant shared by every instance of this service.
const lockID = 7_242_031_101

func withMigrationLock(ctx context.Context, pool *pgxpool.Pool, fn func(conn *pgxpool.Conn) error) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, lockID); err != nil {
		return err
	}
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, lockID) //nolint:errcheck // released with the session anyway

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migration (
		version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	return fn(conn)
}

// Apply runs the Postgres migrations under an advisory lock so concurrent
// instances don't race.
func Apply(ctx context.Context, pool *pgxpool.Pool) error {
	return withMigrationLock(ctx, pool, func(conn *pgxpool.Conn) error {
		names, err := sorted("postgres")
		if err != nil {
			return err
		}
		for _, name := range names {
			var applied bool
			if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migration WHERE version = $1)`, name).Scan(&applied); err != nil {
				return err
			}
			if applied {
				continue
			}
			sql, err := files.ReadFile(name)
			if err != nil {
				return err
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				tx.Rollback(ctx) //nolint:errcheck // the Exec error is the one to report
				return fmt.Errorf("migration %s: %w", name, err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO schema_migration (version) VALUES ($1)`, name); err != nil {
				tx.Rollback(ctx) //nolint:errcheck
				return err
			}
			if err := tx.Commit(ctx); err != nil {
				return err
			}
			slog.Info("migration applied", "store", "postgres", "version", name)
		}
		return nil
	})
}

func sorted(dir string) ([]string, error) {
	names, err := fs.Glob(files, dir+"/*.sql")
	sort.Strings(names)
	return names, err
}

// queryUserToken stands for the read-only user's name in a migration.
const queryUserToken = "{{query_user}}"

var userName = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// migrationLedger records applied ClickHouse migrations in Postgres, so a
// cold start can tell whether ClickHouse is current - and skip waking it -
// without asking ClickHouse itself (#401).
type migrationLedger interface {
	applied(ctx context.Context, version string, applied *bool) error
	record(ctx context.Context, version string) error
}

type postgresLedger struct{ conn *pgxpool.Conn }

func (l postgresLedger) applied(ctx context.Context, version string, applied *bool) error {
	return l.conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migration WHERE version = $1)`, version).Scan(applied)
}

func (l postgresLedger) record(ctx context.Context, version string) error {
	_, err := l.conn.Exec(ctx, `INSERT INTO schema_migration (version) VALUES ($1) ON CONFLICT (version) DO NOTHING`, version)
	return err
}

func (c *ClickHouse) defaults() {
	if c.Client == nil {
		c.Client = &http.Client{Timeout: 60 * time.Second}
	}
	if c.WakeWait == 0 {
		c.WakeWait = 150 * time.Second
	}
	if c.RetryEvery == 0 {
		c.RetryEvery = 5 * time.Second
	}
}

// ApplyClickHouse makes no ClickHouse call when Postgres records every
// ClickHouse migration as applied; otherwise it applies the pending files
// and records each one in Postgres, returning the files that were pending at
// entry. A file that names the query user is pending only when a query user
// is configured, so a start without one never wakes ClickHouse for a
// migration it would defer anyway. It holds the migration lock across any
// wake, so concurrent cold starts serialize and later ones see "current".
func ApplyClickHouse(ctx context.Context, pool *pgxpool.Pool, c *ClickHouse) ([]string, error) {
	if pool == nil {
		return nil, fmt.Errorf("applying clickhouse migrations: nil postgres pool")
	}
	if c == nil {
		return nil, fmt.Errorf("applying clickhouse migrations: nil clickhouse config")
	}
	if err := c.validQueryUser(); err != nil {
		return nil, err
	}
	var pending []string
	err := withMigrationLock(ctx, pool, func(conn *pgxpool.Conn) error {
		var err error
		pending, err = applyClickHouse(ctx, postgresLedger{conn: conn}, c)
		return err
	})
	return pending, err
}

// applyClickHouse decides from the ledger whether anything is pending and, only
// when it is, applies those files and records each in the ledger. Keeping the
// short-circuit here means the tests without a Postgres pool exercise the same
// ordering as production. ApplyClickHouse adds the nil guards and the
// validQueryUser check, then holds the advisory lock around this call with the
// postgresLedger.
func applyClickHouse(ctx context.Context, ledger migrationLedger, c *ClickHouse) ([]string, error) {
	pending, err := pendingClickHouse(ctx, ledger, c)
	if err != nil {
		return nil, err
	}
	if len(pending) == 0 {
		return pending, nil
	}
	if err := c.applyPending(ctx, pending, func(name string) error {
		if err := ledger.record(ctx, name); err != nil {
			return fmt.Errorf("recording clickhouse migration %s in postgres: %w", name, err)
		}
		return nil
	}); err != nil {
		return pending, err
	}
	return pending, nil
}

func pendingClickHouse(ctx context.Context, ledger migrationLedger, ch *ClickHouse) ([]string, error) {
	names, err := sorted("clickhouse")
	if err != nil {
		return nil, err
	}
	var pending []string
	for _, name := range names {
		raw, err := files.ReadFile(name)
		if err != nil {
			return nil, err
		}
		text := string(raw)
		var applied bool
		if err := ledger.applied(ctx, name, &applied); err != nil {
			return nil, err
		}
		if applied {
			continue
		}
		if strings.Contains(text, queryUserToken) && ch.QueryUser == "" {
			slog.Warn("clickhouse migration left for a start with a query user", "version", name)
			continue
		}
		pending = append(pending, name)
	}
	return pending, nil
}

// ClickHouse applies the telemetry-plane migrations over the HTTP
// interface. Every statement is idempotent (IF NOT EXISTS), and a
// schema_migration table records each applied file.
type ClickHouse struct {
	URL, User, Password string
	// QueryUser is the read-only user the row policies bind to. A migration
	// that names it fails when the user does not exist, and is left for a
	// later start when QueryUser is empty.
	QueryUser string
	Client    *http.Client
	// WakeWait bounds the wait for an idle service to wake; it ends inside
	// Cloud Run's 240 s startup window.
	WakeWait time.Duration
	// RetryEvery spaces the wake attempts.
	RetryEvery time.Duration
}

// Apply applies every ClickHouse migration directly against ClickHouse,
// without the Postgres ledger. Production startup uses ApplyClickHouse; this
// remains for callers with no Postgres pool (the api/query test setup).
func (c ClickHouse) Apply(ctx context.Context) error {
	names, err := sorted("clickhouse")
	if err != nil {
		return err
	}
	ch := c
	return ch.applyPending(ctx, names, func(string) error { return nil })
}

func (c *ClickHouse) applyPending(ctx context.Context, pending []string, onApplied func(string) error) error {
	if err := c.validQueryUser(); err != nil {
		return err
	}
	c.defaults()
	if err := c.awake(ctx); err != nil {
		return err
	}
	if err := c.exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migration (version String, applied_at DateTime DEFAULT now())
		ENGINE = MergeTree ORDER BY version`); err != nil {
		return err
	}
	for _, name := range pending {
		already, err := c.query(ctx, fmt.Sprintf(`SELECT count() FROM schema_migration WHERE version = '%s'`, name))
		if err != nil {
			return err
		}
		count, err := countOf(already)
		if err != nil {
			return fmt.Errorf("clickhouse migration %s: counting applied rows: %w", name, err)
		}
		backfilled := count != 0
		if !backfilled {
			raw, err := files.ReadFile(name)
			if err != nil {
				return err
			}
			text := string(raw)
			if strings.Contains(text, queryUserToken) {
				if c.QueryUser == "" {
					slog.Warn("clickhouse migration left for a start with a query user", "version", name)
					continue
				}
				if err := c.requireUser(ctx); err != nil {
					return fmt.Errorf("clickhouse migration %s: %w", name, err)
				}
				text = strings.ReplaceAll(text, queryUserToken, c.QueryUser)
			}
			for _, stmt := range Statements(text) {
				if err := c.exec(ctx, stmt); err != nil {
					return fmt.Errorf("clickhouse migration %s: %w", name, err)
				}
			}
			if err := c.exec(ctx, fmt.Sprintf(`INSERT INTO schema_migration (version) VALUES ('%s')`, name)); err != nil {
				return err
			}
		}
		if err := onApplied(name); err != nil {
			return err
		}
		if backfilled {
			slog.Info("migration already applied in clickhouse; skipped", "store", "clickhouse", "version", name)
		} else {
			slog.Info("migration applied", "store", "clickhouse", "version", name)
		}
	}
	return nil
}

// validQueryUser rejects a configured query user that is not a plain name
// before any ClickHouse call, so a misconfigured start fails fast instead of
// waking ClickHouse first (#518). An empty name is valid: the row-policy
// migration is deferred for a later start.
func (c *ClickHouse) validQueryUser() error {
	if c.QueryUser != "" && !userName.MatchString(c.QueryUser) {
		return fmt.Errorf("query user %q is not a plain name", c.QueryUser)
	}
	return nil
}

// countOf parses a ClickHouse count() payload as an integer; anything
// else (empty or garbage body) is an error, never silently "applied" (#518).
func countOf(payload string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(payload))
	if err != nil {
		return 0, fmt.Errorf("unexpected clickhouse count %q: %w", strings.TrimSpace(payload), err)
	}
	return n, nil
}

// requireUser fails closed when the query user is missing: a row policy
// for a user that does not exist protects nothing.
func (c *ClickHouse) requireUser(ctx context.Context) error {
	if err := c.validQueryUser(); err != nil {
		return err
	}
	n, err := c.query(ctx, fmt.Sprintf(`SELECT count() FROM system.users WHERE name = '%s'`, c.QueryUser))
	if err != nil {
		return err
	}
	count, err := countOf(n)
	if err != nil {
		return fmt.Errorf("counting query users: %w", err)
	}
	if count == 0 {
		return fmt.Errorf("query user %q does not exist", c.QueryUser)
	}
	return nil
}

// Statements splits a migration file on lines that end a statement with ;
// (ClickHouse's HTTP interface takes one statement per request). Lines
// starting with -- are comments.
func Statements(sql string) []string {
	var out []string
	var cur strings.Builder
	for _, line := range strings.Split(sql, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "--") {
			continue
		}
		cur.WriteString(line)
		cur.WriteString("\n")
		if strings.HasSuffix(trimmed, ";") {
			stmt := strings.TrimSuffix(strings.TrimSpace(cur.String()), ";")
			if stmt != "" {
				out = append(out, stmt)
			}
			cur.Reset()
		}
	}
	if rest := strings.TrimSpace(cur.String()); rest != "" {
		out = append(out, rest)
	}
	return out
}

// awake retries SELECT 1 until ClickHouse answers: an idle ClickHouse Cloud
// service wakes on the first request and can take minutes.
func (c *ClickHouse) awake(ctx context.Context) error {
	deadline := time.Now().Add(c.WakeWait)
	for attempt := 1; ; attempt++ {
		_, err := c.query(ctx, "SELECT 1")
		if err == nil {
			return nil
		}
		if !time.Now().Add(c.RetryEvery).Before(deadline) {
			return fmt.Errorf("clickhouse not awake after %s: %w", c.WakeWait, err)
		}
		slog.Warn("clickhouse not answering; retrying", "store", "clickhouse", "attempt", attempt, "error", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(c.RetryEvery):
		}
	}
}

func (c *ClickHouse) exec(ctx context.Context, stmt string) error {
	_, err := c.query(ctx, stmt)
	return err
}

func (c *ClickHouse) query(ctx context.Context, stmt string) (string, error) {
	u, err := url.Parse(c.URL)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewBufferString(stmt))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(c.User, c.Password)
	res, err := c.Client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("clickhouse %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	return string(body), nil
}
