package brain

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

type Driver string

const (
	DriverSQLite   Driver = "sqlite"
	DriverPostgres Driver = "postgres"
)

type Store struct {
	db          *sql.DB
	driver      Driver
	artifactDir string
	hasPgVector bool
	searchCaps  SearchCapabilities
	writeMu     sync.Mutex
	notifyMu    sync.RWMutex
	notifier    func(PulseEvent)
}

type rowScanner interface{ Scan(dest ...any) error }
type filterCond struct {
	expr string
	val  any
	ok   bool
}

func scanAll[T any](rows *sql.Rows, err error, scan func(rowScanner) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func scanOne[T any](row *sql.Row, scan func(rowScanner) (T, error)) (*T, error) {
	v, err := scan(row)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func queryAll[T any](ctx context.Context, s *Store, q string, scan func(rowScanner) (T, error), args ...any) ([]T, error) {
	rows, err := s.query(ctx, q, args...)
	return scanAll(rows, err, scan)
}

func queryFiltered[T any](ctx context.Context, s *Store, base, suffix string, limit int, scan func(rowScanner) (T, error), conds ...filterCond) ([]T, error) {
	q, hasWhere := base, strings.Contains(strings.ToUpper(base), " WHERE ")
	var args []any
	for _, c := range conds {
		if !c.ok {
			continue
		}
		kw := " WHERE "
		if hasWhere {
			kw = " AND "
		}
		q, hasWhere = q+kw+c.expr, true
		if strings.ContainsRune(c.expr, '?') {
			args = append(args, c.val)
		}
	}
	if suffix != "" {
		q += " " + suffix
	}
	if limit > 0 {
		q += " LIMIT ?"
		args = append(args, limit)
	}
	return queryAll(ctx, s, q, scan, args...)
}

func scanString(r rowScanner) (string, error) {
	var s string
	return s, r.Scan(&s)
}

func setDefault[T comparable](dst *T, def T) {
	var zero T
	if *dst == zero {
		*dst = def
	}
}

func defaultStr(val, def string) string {
	if val != "" {
		return val
	}
	return def
}

func marshalJSON(v any) string {
	if v == nil {
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func marshalStringSlice(s []string) string {
	if s == nil {
		s = []string{}
	}
	b, _ := json.Marshal(s)
	return string(b)
}

func unmarshalInto(raw string, dst any) {
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), dst)
	}
}

func unmarshalPtr[T any](raw string) *T {
	if raw == "" {
		return nil
	}
	var v T
	if json.Unmarshal([]byte(raw), &v) != nil {
		return nil
	}
	return &v
}

// OpenStore initializes the dual-driver store and applies embedded migrations.
// dsnRewrite lets tests run the same suites on another database. See package testdb.
var dsnRewrite func(driver, dsn string) (string, string)

// SetTestDSNRewrite installs the rewrite. Only tests call it.
func SetTestDSNRewrite(fn func(driver, dsn string) (string, string)) { dsnRewrite = fn }

func OpenStore(ctx context.Context, driver Driver, dsn, artifactDir string) (*Store, error) {
	if dsnRewrite != nil {
		d, newDSN := dsnRewrite(string(driver), dsn)
		driver, dsn = Driver(d), newDSN
	}
	artifactDir = defaultStr(artifactDir, filepath.Join(os.TempDir(), "pantheon-artifacts"))
	if err := os.MkdirAll(artifactDir, 0o750); err != nil {
		return nil, fmt.Errorf("create artifact dir: %w", err)
	}
	if entries, err := os.ReadDir(artifactDir); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() {
				_ = os.Chmod(filepath.Join(artifactDir, ent.Name()), 0o640)
			}
		}
	}
	var db *sql.DB
	var err error
	switch driver {
	case DriverSQLite:
		const pragmas = "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
		if dsn == "" {
			dsn = "file:pantheon.db?" + pragmas
		} else if !strings.Contains(dsn, "?") && !strings.HasPrefix(dsn, ":memory:") {
			if dir := filepath.Dir(dsn); dir != "" && dir != "." {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return nil, fmt.Errorf("create sqlite dir: %w", err)
				}
			}
			dsn = "file:" + dsn + "?" + pragmas
		}
		if db, err = sql.Open("sqlite", dsn); err != nil {
			return nil, fmt.Errorf("open sqlite: %w", err)
		}
		db.SetMaxOpenConns(1)
	case DriverPostgres:
		if dsn == "" {
			return nil, fmt.Errorf("postgres dsn is required")
		}
		if db, err = sql.Open("pgx", dsn); err != nil {
			return nil, fmt.Errorf("open postgres: %w", err)
		}
		db.SetMaxOpenConns(25)
		db.SetMaxIdleConns(10)
		db.SetConnMaxLifetime(30 * time.Minute)
	default:
		return nil, fmt.Errorf("unsupported database driver: %q", driver)
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping %s: %w", driver, err)
	}
	s := &Store{db: db, driver: driver, artifactDir: artifactDir}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate %s: %w", driver, err)
	}
	return s, nil
}

func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}
func (s *Store) Driver() Driver                 { return s.driver }
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

func (s *Store) rebind(query string) string {
	if s.driver != DriverPostgres || !strings.ContainsRune(query, '?') {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 16)
	for i, idx := 0, 1; i < len(query); i++ {
		if query[i] == '?' {
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(idx))
			idx++
		} else {
			b.WriteByte(query[i])
		}
	}
	return b.String()
}

func (s *Store) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return s.db.ExecContext(ctx, s.rebind(q), args...)
}
func (s *Store) execErr(ctx context.Context, q string, args ...any) error {
	_, err := s.exec(ctx, q, args...)
	return err
}
func (s *Store) queryRow(ctx context.Context, q string, args ...any) *sql.Row {
	return s.db.QueryRowContext(ctx, s.rebind(q), args...)
}
func (s *Store) query(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return s.db.QueryContext(ctx, s.rebind(q), args...)
}

func (s *Store) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) migrate(ctx context.Context) error {
	if s.driver == DriverPostgres {
		if _, err := s.db.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS vector`); err == nil {
			s.hasPgVector = true
		}
	}
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS projects (id TEXT PRIMARY KEY, name TEXT NOT NULL, stage TEXT NOT NULL DEFAULT 'spark', repo_url TEXT NOT NULL DEFAULT '', default_branch TEXT NOT NULL DEFAULT 'main', manifest_json TEXT NOT NULL DEFAULT '{}', resume_json TEXT NOT NULL DEFAULT '', wake_condition TEXT NOT NULL DEFAULT '', last_touched_at TIMESTAMP NOT NULL, created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS tasks (id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE, title TEXT NOT NULL, brief TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT 'work', status TEXT NOT NULL DEFAULT 'ready', priority INTEGER NOT NULL DEFAULT 50, claimed_by_run_id TEXT NOT NULL DEFAULT '', card_json TEXT NOT NULL DEFAULT '', created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_project_status ON tasks(project_id, status)`,
		`CREATE TABLE IF NOT EXISTS task_edges (task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE, depends_on_task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE, PRIMARY KEY (task_id, depends_on_task_id))`,
		`CREATE TABLE IF NOT EXISTS events (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, parent_event_id TEXT NOT NULL DEFAULT '', project_id TEXT NOT NULL DEFAULT '', run_id TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, payload_json TEXT NOT NULL, compiled BOOLEAN NOT NULL DEFAULT FALSE, created_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS event_seq_counter (id INTEGER PRIMARY KEY, value BIGINT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_events_session_created ON events(session_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_events_project_compiled ON events(project_id, compiled)`,
		`CREATE INDEX IF NOT EXISTS idx_events_project_created ON events(project_id, created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS agents (id TEXT PRIMARY KEY, space_id TEXT NOT NULL DEFAULT '', parent_id TEXT NOT NULL DEFAULT '', name TEXT NOT NULL, purpose TEXT NOT NULL DEFAULT '', intent TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'running', wait_reason TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', budget_json TEXT NOT NULL DEFAULT '{}', reserved_json TEXT NOT NULL DEFAULT '{}', spent_json TEXT NOT NULL DEFAULT '{}', lease_owner TEXT NOT NULL DEFAULT '', lease_epoch BIGINT NOT NULL DEFAULT 0, lease_until TIMESTAMP NULL, checkpoint TEXT NOT NULL DEFAULT '', result_id TEXT NOT NULL DEFAULT '', started_at TIMESTAMP NOT NULL, finished_at TIMESTAMP NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_agents_space ON agents(space_id)`,
		`CREATE TABLE IF NOT EXISTS tool_calls (agent_id TEXT NOT NULL, seq BIGINT NOT NULL, lease_epoch BIGINT NOT NULL, tool TEXT NOT NULL, args_json TEXT NOT NULL DEFAULT '{}', effect TEXT NOT NULL DEFAULT 'read', status TEXT NOT NULL DEFAULT 'intent', result_json TEXT NOT NULL DEFAULT '', created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL, PRIMARY KEY (agent_id, seq))`,
		`CREATE INDEX IF NOT EXISTS idx_tool_calls_agent_status ON tool_calls(agent_id, status)`,
		`CREATE TABLE IF NOT EXISTS previews (id TEXT PRIMARY KEY, agent_id TEXT NOT NULL DEFAULT '', space_id TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT 'static', url TEXT NOT NULL DEFAULT '', artifact_id TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'ready', expires_at TIMESTAMP NULL, created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL, blob_hash TEXT NOT NULL DEFAULT '', target_url TEXT NOT NULL DEFAULT '', sandbox_json TEXT NOT NULL DEFAULT '')`,
		`CREATE INDEX IF NOT EXISTS idx_previews_space ON previews(space_id)`,
		`CREATE TABLE IF NOT EXISTS blocked_items (id TEXT PRIMARY KEY, space_id TEXT NOT NULL DEFAULT '', agent_id TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT 'question', title TEXT NOT NULL, body TEXT NOT NULL DEFAULT '', resume TEXT NOT NULL DEFAULT '', opened_at TIMESTAMP NOT NULL, closed_at TIMESTAMP NULL, answer_json TEXT NOT NULL DEFAULT '')`,
		`CREATE INDEX IF NOT EXISTS idx_blocked_items_space_open ON blocked_items(space_id, closed_at)`,
		`CREATE TABLE IF NOT EXISTS guard_overrides (agent_id TEXT NOT NULL, command_hash TEXT NOT NULL, space_id TEXT NOT NULL DEFAULT '', blocked_id TEXT NOT NULL DEFAULT '', command TEXT NOT NULL DEFAULT '', rule TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL DEFAULT '', consumed BOOLEAN NOT NULL DEFAULT FALSE, created_at TIMESTAMP NOT NULL, consumed_at TIMESTAMP NULL, PRIMARY KEY (agent_id, command_hash))`,
		`CREATE TABLE IF NOT EXISTS checked_rules (id TEXT PRIMARY KEY, space_id TEXT NOT NULL DEFAULT '', title TEXT NOT NULL, kind TEXT NOT NULL DEFAULT '', spec_json TEXT NOT NULL DEFAULT '{}', enabled BOOLEAN NOT NULL DEFAULT TRUE, created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS watchers (id TEXT PRIMARY KEY, space_id TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, config_json TEXT NOT NULL DEFAULT '{}', every_sec INTEGER NOT NULL DEFAULT 0, next_at TIMESTAMP NULL, cooldown_sec INTEGER NOT NULL DEFAULT 0, max_attempts INTEGER NOT NULL DEFAULT 2, enabled BOOLEAN NOT NULL DEFAULT TRUE)`,
		`CREATE TABLE IF NOT EXISTS remote_jobs (id TEXT PRIMARY KEY, agent_id TEXT NOT NULL DEFAULT '', space_id TEXT NOT NULL DEFAULT '', worker_name TEXT NOT NULL DEFAULT 'hermes', repo TEXT NOT NULL DEFAULT '', commit_rev TEXT NOT NULL DEFAULT '', script_path TEXT NOT NULL DEFAULT '', args_json TEXT NOT NULL DEFAULT '[]', status TEXT NOT NULL DEFAULT 'queued', output TEXT NOT NULL DEFAULT '', exit_code INTEGER NOT NULL DEFAULT 0, claim_token TEXT NOT NULL DEFAULT '', lease_until TIMESTAMP NULL, created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_remote_jobs_worker_status ON remote_jobs(worker_name, status, created_at ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_remote_jobs_agent ON remote_jobs(agent_id)`,
		`CREATE TABLE IF NOT EXISTS incidents (fingerprint TEXT PRIMARY KEY, space_id TEXT NOT NULL DEFAULT '', watcher_id TEXT NOT NULL DEFAULT '', first_at TIMESTAMP NOT NULL, last_at TIMESTAMP NOT NULL, attempts INTEGER NOT NULL DEFAULT 0, agent_id TEXT NOT NULL DEFAULT '', state TEXT NOT NULL DEFAULT 'open', finding TEXT NOT NULL DEFAULT '', coalesced INTEGER NOT NULL DEFAULT 0, blocked_id TEXT NOT NULL DEFAULT '', last_attempt_at TIMESTAMP NULL)`,
		`CREATE TABLE IF NOT EXISTS claims (id TEXT PRIMARY KEY, scope TEXT NOT NULL, layer TEXT NOT NULL, statement TEXT NOT NULL, provenance_json TEXT NOT NULL DEFAULT '{}', status TEXT NOT NULL DEFAULT 'active', superseded_by TEXT NOT NULL DEFAULT '', confidence DOUBLE PRECISION NOT NULL DEFAULT 0.8, verify_cmd TEXT NOT NULL DEFAULT '', expires_at TIMESTAMP NULL, embedding BYTEA NULL, created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_claims_scope_status ON claims(scope, status)`,
		`CREATE TABLE IF NOT EXISTS compiled_contexts (scope TEXT PRIMARY KEY, version INTEGER NOT NULL DEFAULT 1, packet_markdown TEXT NOT NULL, token_count INTEGER NOT NULL DEFAULT 0, last_event_id TEXT NOT NULL DEFAULT '', compiled_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS runs (id TEXT PRIMARY KEY, task_id TEXT NOT NULL DEFAULT '', project_id TEXT NOT NULL, engine TEXT NOT NULL DEFAULT 'api', tank_id TEXT NOT NULL DEFAULT '', role TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', route_reason TEXT NOT NULL DEFAULT '', worker_driver TEXT NOT NULL DEFAULT 'k8s-job', status TEXT NOT NULL DEFAULT 'queued', steps INTEGER NOT NULL DEFAULT 0, input_tokens INTEGER NOT NULL DEFAULT 0, cached_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0, cost_usd DOUBLE PRECISION NOT NULL DEFAULT 0, budget_json TEXT NOT NULL DEFAULT '{}', verdict_json TEXT NOT NULL DEFAULT '', started_at TIMESTAMP NOT NULL, finished_at TIMESTAMP NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_runs_project_started ON runs(project_id, started_at DESC)`,
		`CREATE TABLE IF NOT EXISTS artifacts (id TEXT PRIMARY KEY, project_id TEXT NOT NULL DEFAULT '', run_id TEXT NOT NULL DEFAULT '', filename TEXT NOT NULL DEFAULT '', mime_type TEXT NOT NULL DEFAULT 'text/plain', size_bytes BIGINT NOT NULL DEFAULT 0, sha256 TEXT NOT NULL DEFAULT '', storage_path TEXT NOT NULL, created_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS recipes (id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, scope TEXT NOT NULL DEFAULT 'global', description TEXT NOT NULL DEFAULT '', typescript_sig TEXT NOT NULL DEFAULT '', code_js TEXT NOT NULL, success_count INTEGER NOT NULL DEFAULT 0, approved BOOLEAN NOT NULL DEFAULT FALSE, created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS tanks (id TEXT PRIMARY KEY, logical_model TEXT NOT NULL, engine_adapter TEXT NOT NULL, endpoint TEXT NOT NULL DEFAULT '', provider_secret_ref TEXT NOT NULL DEFAULT '', cost_tier TEXT NOT NULL DEFAULT 'metered', window_type TEXT NOT NULL DEFAULT 'unlimited', remaining_pct DOUBLE PRECISION NOT NULL DEFAULT 100.0, reset_at TIMESTAMP NULL, priority INTEGER NOT NULL DEFAULT 100, enabled BOOLEAN NOT NULL DEFAULT TRUE)`,
		`CREATE TABLE IF NOT EXISTS evaluations (id TEXT PRIMARY KEY, task_id TEXT NOT NULL DEFAULT '', project_id TEXT NOT NULL, category TEXT NOT NULL DEFAULT 'general', champion_run_id TEXT NOT NULL, challenger_run_id TEXT NOT NULL, champion_sensors_ok BOOLEAN NOT NULL DEFAULT FALSE, challenger_sensors_ok BOOLEAN NOT NULL DEFAULT FALSE, human_winner TEXT NOT NULL DEFAULT '', notes TEXT NOT NULL DEFAULT '', created_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS tank_usage (logical_model TEXT PRIMARY KEY, requests BIGINT NOT NULL DEFAULT 0, input_tokens BIGINT NOT NULL DEFAULT 0, cached_tokens BIGINT NOT NULL DEFAULT 0, output_tokens BIGINT NOT NULL DEFAULT 0, cost_usd DOUBLE PRECISION NOT NULL DEFAULT 0, updated_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS model_policies (scope TEXT NOT NULL, role TEXT NOT NULL, primary_model TEXT NOT NULL DEFAULT '', fallbacks_json TEXT NOT NULL DEFAULT '[]', enabled BOOLEAN NOT NULL DEFAULT TRUE, updated_at TIMESTAMP NOT NULL, PRIMARY KEY (scope, role))`,
		`CREATE TABLE IF NOT EXISTS scoreboard_stats (role TEXT NOT NULL, model TEXT NOT NULL, runs BIGINT NOT NULL DEFAULT 0, passes BIGINT NOT NULL DEFAULT 0, total_steps BIGINT NOT NULL DEFAULT 0, speed_samples BIGINT NOT NULL DEFAULT 0, sum_tok_per_sec DOUBLE PRECISION NOT NULL DEFAULT 0, sum_ttft_ms DOUBLE PRECISION NOT NULL DEFAULT 0, compare_wins BIGINT NOT NULL DEFAULT 0, actual_spend_usd DOUBLE PRECISION NOT NULL DEFAULT 0, list_value_usd DOUBLE PRECISION NOT NULL DEFAULT 0, updated_at TIMESTAMP NOT NULL, PRIMARY KEY (role, model))`,
		`CREATE TABLE IF NOT EXISTS run_steps (id TEXT PRIMARY KEY, run_id TEXT NOT NULL, project_id TEXT NOT NULL DEFAULT '', seq INTEGER NOT NULL DEFAULT 0, step_name TEXT NOT NULL, phase TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'running', role TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', route_reason TEXT NOT NULL DEFAULT '', summary TEXT NOT NULL DEFAULT '', files_json TEXT NOT NULL DEFAULT '[]', stdout_tail TEXT NOT NULL DEFAULT '', stderr_tail TEXT NOT NULL DEFAULT '', tokens_per_sec DOUBLE PRECISION NOT NULL DEFAULT 0, elapsed_ms BIGINT NOT NULL DEFAULT 0, started_at TIMESTAMP NOT NULL, finished_at TIMESTAMP NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_run_steps_run_seq ON run_steps(run_id, seq)`,
		`CREATE TABLE IF NOT EXISTS run_steers (id TEXT PRIMARY KEY, run_id TEXT NOT NULL, message TEXT NOT NULL, created_at TIMESTAMP NOT NULL, applied_at TIMESTAMP NULL, applied_step TEXT NOT NULL DEFAULT '')`,
		`CREATE INDEX IF NOT EXISTS idx_run_steers_run_created ON run_steers(run_id, created_at)`,
		`CREATE TABLE IF NOT EXISTS pantheon_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS push_subscriptions (id TEXT PRIMARY KEY, endpoint TEXT NOT NULL UNIQUE, p256dh TEXT NOT NULL, auth TEXT NOT NULL, user_agent TEXT NOT NULL DEFAULT '', created_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS forge_changes (id TEXT PRIMARY KEY, space_id TEXT NOT NULL, change_id TEXT NOT NULL DEFAULT '', commit_id TEXT NOT NULL DEFAULT '', parent_ids_json TEXT NOT NULL DEFAULT '[]', run_id TEXT NOT NULL DEFAULT '', title TEXT NOT NULL, summary TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'forging', has_conflict BOOLEAN NOT NULL DEFAULT FALSE, behavior_changed BOOLEAN NOT NULL DEFAULT TRUE, diff_ast TEXT NOT NULL DEFAULT '', diff_text TEXT NOT NULL DEFAULT '', additions INTEGER NOT NULL DEFAULT 0, deletions INTEGER NOT NULL DEFAULT 0, preview_url TEXT NOT NULL DEFAULT '', screenshot_artifact_id TEXT NOT NULL DEFAULT '', pre_land_op_id TEXT NOT NULL DEFAULT '', post_land_op_id TEXT NOT NULL DEFAULT '', files_json TEXT NOT NULL DEFAULT '{}', file_count INTEGER NOT NULL DEFAULT 0, created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_forge_changes_space_updated ON forge_changes(space_id, updated_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_forge_changes_run ON forge_changes(run_id)`,
		`CREATE TABLE IF NOT EXISTS space_symbols (id TEXT PRIMARY KEY, space_id TEXT NOT NULL, file_path TEXT NOT NULL, symbol_name TEXT NOT NULL, kind TEXT NOT NULL DEFAULT 'symbol', signature TEXT NOT NULL DEFAULT '', line INTEGER NOT NULL DEFAULT 0, callers_json TEXT NOT NULL DEFAULT '[]', updated_at TIMESTAMP NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_space_symbols_space_name ON space_symbols(space_id, symbol_name)`,
		`CREATE TABLE IF NOT EXISTS forge_xray_events (id TEXT PRIMARY KEY, change_id TEXT NOT NULL, run_id TEXT NOT NULL DEFAULT '', source TEXT NOT NULL DEFAULT 'worker', kind TEXT NOT NULL DEFAULT 'exec', bin_name TEXT NOT NULL DEFAULT '', target TEXT NOT NULL DEFAULT '', detail TEXT NOT NULL DEFAULT '', created_at TIMESTAMP NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_forge_xray_change_created ON forge_xray_events(change_id, created_at ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_forge_xray_run_created ON forge_xray_events(run_id, created_at ASC)`,
		`CREATE TABLE IF NOT EXISTS forge_checkpoints (id TEXT PRIMARY KEY, change_id TEXT NOT NULL, run_id TEXT NOT NULL DEFAULT '', step_num INTEGER NOT NULL DEFAULT 0, kind TEXT NOT NULL DEFAULT 'workspace', blake3_hash TEXT NOT NULL DEFAULT '', commit_id TEXT NOT NULL DEFAULT '', state_json TEXT NOT NULL DEFAULT '{}', size_bytes BIGINT NOT NULL DEFAULT 0, created_at TIMESTAMP NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_forge_checkpoints_change_created ON forge_checkpoints(change_id, created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS passkey_credentials (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, credential_id TEXT NOT NULL UNIQUE, public_key_cose BYTEA NOT NULL, sign_count BIGINT NOT NULL DEFAULT 0, name TEXT NOT NULL DEFAULT '', prf_supported BOOLEAN NOT NULL DEFAULT FALSE, created_at TIMESTAMP NOT NULL, last_used_at TIMESTAMP NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_passkey_user ON passkey_credentials(user_id)`,
		`CREATE TABLE IF NOT EXISTS run_dispatches (run_id TEXT PRIMARY KEY REFERENCES runs(id) ON DELETE CASCADE, input_json TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS run_journal (run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE, seq INTEGER NOT NULL, name TEXT NOT NULL, output_b64 TEXT NOT NULL, created_at TIMESTAMP NOT NULL, PRIMARY KEY (run_id, seq))`,
		`CREATE TABLE IF NOT EXISTS run_cancellation_cleanup (run_id TEXT PRIMARY KEY REFERENCES runs(id) ON DELETE CASCADE, attempted_at TIMESTAMP NULL, completed_at TIMESTAMP NULL)`,
		`CREATE TABLE IF NOT EXISTS forge_delivery_events (change_id TEXT NOT NULL REFERENCES forge_changes(id) ON DELETE CASCADE, kind TEXT NOT NULL, commit_id TEXT NOT NULL DEFAULT '', mirrored BOOLEAN NOT NULL DEFAULT FALSE, related_run_id TEXT NOT NULL DEFAULT '', detail TEXT NOT NULL DEFAULT '', created_at TIMESTAMP NOT NULL, PRIMARY KEY(change_id, kind))`,
		`CREATE TABLE IF NOT EXISTS forge_gate_retries (change_id TEXT PRIMARY KEY REFERENCES forge_changes(id) ON DELETE CASCADE, choice TEXT NOT NULL, input_json TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS trace_spans (id TEXT PRIMARY KEY, trace_id TEXT NOT NULL, span_id TEXT NOT NULL, parent_span_id TEXT NOT NULL DEFAULT '', run_id TEXT NOT NULL DEFAULT '', space_id TEXT NOT NULL DEFAULT '', op TEXT NOT NULL, service TEXT NOT NULL DEFAULT 'pantheond', status TEXT NOT NULL DEFAULT 'ok', started_at TIMESTAMP NOT NULL, duration_ms BIGINT NOT NULL DEFAULT 0, attrs_json TEXT NOT NULL DEFAULT '{}')`,
		`CREATE INDEX IF NOT EXISTS idx_trace_spans_trace ON trace_spans(trace_id, started_at ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_trace_spans_run ON trace_spans(run_id, started_at ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_trace_spans_started ON trace_spans(started_at DESC)`,
		`CREATE TABLE IF NOT EXISTS lessons (id TEXT PRIMARY KEY, space_id TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, cue TEXT NOT NULL, action TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'candidate', support INTEGER NOT NULL DEFAULT 0, dedupe_key TEXT NOT NULL UNIQUE, status_actor TEXT NOT NULL DEFAULT '', status_changed_at TIMESTAMP NULL, created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_lessons_space_status ON lessons(space_id, status)`,
		`CREATE TABLE IF NOT EXISTS lesson_evidence (lesson_id TEXT NOT NULL REFERENCES lessons(id) ON DELETE CASCADE, source_kind TEXT NOT NULL, source_id TEXT NOT NULL, detail TEXT NOT NULL DEFAULT '', created_at TIMESTAMP NOT NULL, withdrawn_at TIMESTAMP NULL, PRIMARY KEY (lesson_id, source_kind, source_id))`,
		`CREATE INDEX IF NOT EXISTS idx_lesson_evidence_live ON lesson_evidence(lesson_id, withdrawn_at)`,
		`CREATE TABLE IF NOT EXISTS lesson_usage (lesson_id TEXT NOT NULL REFERENCES lessons(id) ON DELETE CASCADE, run_id TEXT NOT NULL, mode TEXT NOT NULL, created_at TIMESTAMP NOT NULL, PRIMARY KEY (lesson_id, run_id, mode))`,
		`CREATE INDEX IF NOT EXISTS idx_lesson_usage_run ON lesson_usage(run_id, created_at DESC)`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec migration: %w\nSQL: %s", err, stmt)
		}
	}
	for _, alter := range []string{
		`ALTER TABLE claims ADD COLUMN author TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE claims ADD COLUMN model TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE claims ADD COLUMN about_json TEXT NOT NULL DEFAULT '[]'`,
		`ALTER TABLE artifacts ADD COLUMN project_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE artifacts ADD COLUMN filename TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE projects ADD COLUMN resume_json TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN role TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN route_reason TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE run_steps ADD COLUMN thinking TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE run_steps ADD COLUMN output_tokens INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE run_steps ADD COLUMN attempt INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE run_steps ADD COLUMN detail TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE run_steps ADD COLUMN wait_reason TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE run_steps ADD COLUMN wait_ms BIGINT NOT NULL DEFAULT 0`,
		`ALTER TABLE runs ADD COLUMN brief TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN trace_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN mode TEXT NOT NULL DEFAULT 'bundle'`,
		`ALTER TABLE runs ADD COLUMN status_reason TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN status_actor TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN status_changed_at TIMESTAMP NULL`,
		`ALTER TABLE forge_changes ADD COLUMN brief TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE forge_changes ADD COLUMN short_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE forge_changes ADD COLUMN retry_of TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE forge_changes ADD COLUMN prev_status TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE forge_changes ADD COLUMN status_reason TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE forge_changes ADD COLUMN status_actor TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE forge_changes ADD COLUMN status_changed_at TIMESTAMP NULL`,
		`ALTER TABLE forge_changes ADD COLUMN gate_json TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE forge_changes ADD COLUMN deleted_files_json TEXT NOT NULL DEFAULT '[]'`,
		`ALTER TABLE events ADD COLUMN seq BIGINT`,
		`ALTER TABLE events ADD COLUMN agent_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE events ADD COLUMN data TEXT NOT NULL DEFAULT '{}'`,
	} {
		_, _ = s.db.ExecContext(ctx, alter)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO event_seq_counter (id, value) VALUES (1, (SELECT COALESCE(MAX(seq), 0) FROM events)) ON CONFLICT(id) DO UPDATE SET value = CASE WHEN excluded.value > event_seq_counter.value THEN excluded.value ELSE event_seq_counter.value END`); err != nil {
		return fmt.Errorf("init event seq counter: %w", err)
	}
	for _, stmt := range []string{
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_events_seq ON events(seq) WHERE seq IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_events_project_seq ON events(project_id, seq)`,
		`CREATE INDEX IF NOT EXISTS idx_events_agent_seq ON events(agent_id, seq)`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec v2 event index: %w\nSQL: %s", err, stmt)
		}
	}
	if s.driver == DriverPostgres {
		_, _ = s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_claims_fts ON claims USING GIN (to_tsvector('english', statement))`)
		_, _ = s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_recipes_fts ON recipes USING GIN (to_tsvector('english', name || ' ' || description))`)
	}
	if err := s.execErr(ctx, `UPDATE claims SET scope = 'project:' || scope
		WHERE scope NOT IN ('', 'global') AND scope NOT LIKE '%:%'`); err != nil {
		return fmt.Errorf("normalize Brain claim scopes: %w", err)
	}
	if err := s.execErr(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_forge_short_id ON forge_changes(short_id) WHERE short_id <> ''`); err != nil {
		return err
	}
	if err := s.addColumn(ctx, "forge_changes", "file_count", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	for column, definition := range map[string]string{
		"blob_hash":    "TEXT NOT NULL DEFAULT ''",
		"target_url":   "TEXT NOT NULL DEFAULT ''",
		"sandbox_json": "TEXT NOT NULL DEFAULT ''",
	} {
		if err := s.addColumn(ctx, "previews", column, definition); err != nil {
			return err
		}
	}
	if err := s.addColumn(ctx, "projects", "delivery", "TEXT NOT NULL DEFAULT 'auto'"); err != nil {
		return err
	}
	if err := s.addColumn(ctx, "projects", "delivery_exclude_paths_json", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	if err := s.addColumn(ctx, "projects", "live_check_json", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumn(ctx, "projects", "live_url", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	for column, definition := range map[string]string{
		"command":        "TEXT NOT NULL DEFAULT ''",
		"rule":           "TEXT NOT NULL DEFAULT ''",
		"options_json":   "TEXT NOT NULL DEFAULT '[]'",
		"default_answer": "TEXT NOT NULL DEFAULT ''",
	} {
		if err := s.addColumn(ctx, "blocked_items", column, definition); err != nil {
			return err
		}
	}
	if err := s.addColumn(ctx, "runs", "origin_json", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumn(ctx, "tool_calls", "call_key", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumn(ctx, "run_dispatches", "completed_at", "TIMESTAMP NULL"); err != nil {
		return err
	}
	if err := s.addColumn(ctx, "run_dispatches", "awaiting_land", "BOOLEAN NOT NULL DEFAULT FALSE"); err != nil {
		return err
	}
	for column, definition := range map[string]string{
		"claim_token": "TEXT NOT NULL DEFAULT ''",
		"lease_until": "TIMESTAMP NULL",
	} {
		if err := s.addColumn(ctx, "remote_jobs", column, definition); err != nil {
			return err
		}
	}
	for column, definition := range map[string]string{
		"finding":         "TEXT NOT NULL DEFAULT ''",
		"coalesced":       "INTEGER NOT NULL DEFAULT 0",
		"blocked_id":      "TEXT NOT NULL DEFAULT ''",
		"last_attempt_at": "TIMESTAMP NULL",
	} {
		if err := s.addColumn(ctx, "incidents", column, definition); err != nil {
			return err
		}
	}
	if err := s.migrateForgeNumbers(ctx); err != nil {
		return err
	}
	if err := s.BackfillForgeShortIDs(ctx); err != nil {
		return err
	}
	if err := s.BackfillForgeFileCounts(ctx); err != nil {
		return err
	}
	s.DetectSearchCapabilities(ctx)
	return nil
}

// --- Projects ---

const projectCols = `id, name, stage, repo_url, default_branch, manifest_json, resume_json, wake_condition, last_touched_at, created_at, updated_at, delivery, delivery_exclude_paths_json, live_check_json, live_url`

func scanProject(r rowScanner) (Project, error) {
	var p Project
	var stage, manifestJSON, resumeJSON, excludeJSON, liveCheckJSON string
	if err := r.Scan(&p.ID, &p.Name, &stage, &p.RepoURL, &p.DefaultBranch, &manifestJSON, &resumeJSON, &p.WakeCondition, &p.LastTouchedAt, &p.CreatedAt, &p.UpdatedAt, &p.Delivery, &excludeJSON, &liveCheckJSON, &p.LiveURL); err != nil {
		return p, err
	}
	setProjectStage(&p, ProjectStage(stage))
	p.Resume = unmarshalPtr[ProjectResume](resumeJSON)
	p.LiveCheck = unmarshalPtr[LiveCheck](liveCheckJSON)
	unmarshalInto(excludeJSON, &p.DeliveryExcludePaths)
	if p.DeliveryExcludePaths == nil {
		p.DeliveryExcludePaths = []string{}
	}
	unmarshalInto(manifestJSON, &p.Manifest)
	return p, nil
}

func normalizeProject(p *Project, now time.Time) error {
	setDefault(&p.CreatedAt, now)
	setDefault(&p.UpdatedAt, now)
	setDefault(&p.LastTouchedAt, now)
	if p.Stage != "" && !ValidStage(p.Stage) {
		return fmt.Errorf("invalid Space stage: %q", p.Stage)
	}
	setProjectStage(p, p.Stage)
	setDefault(&p.DefaultBranch, "main")
	if p.Delivery != "" && !p.Delivery.Valid() {
		return fmt.Errorf("delivery must be auto, manual, land, publish, deploy, or review")
	}
	if p.LiveCheck != nil {
		kind := strings.ToLower(strings.TrimSpace(p.LiveCheck.Kind))
		p.LiveCheck.Kind = kind
		if kind != "" || strings.TrimSpace(p.LiveCheck.Target) != "" {
			if !p.LiveCheck.Valid() {
				return fmt.Errorf("live_check kind must be http, flux, ci, release, or command with a target")
			}
		}
		if p.LiveCheck.TimeoutSec <= 0 {
			p.LiveCheck.TimeoutSec = 60
		}
	}
	cleaned := make([]string, 0, len(p.DeliveryExcludePaths))
	for _, pattern := range p.DeliveryExcludePaths {
		if trimmed := strings.TrimSpace(pattern); trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	p.DeliveryExcludePaths = cleaned
	if p.Manifest.AllowedMCPRoutes != nil {
		p.Manifest.AllowedMCPRoutes = CleanMCPRoutes(p.Manifest.AllowedMCPRoutes)
	}
	if p.Manifest.AllowedForkTargets != nil {
		p.Manifest.AllowedForkTargets = CleanMCPRoutes(p.Manifest.AllowedForkTargets)
	}
	return nil
}

func upsertProjectTx(ctx context.Context, tx *sql.Tx, s *Store, p *Project) error {
	liveCheckJSON := ""
	if p.LiveCheck != nil {
		liveCheckJSON = marshalJSON(p.LiveCheck)
	}
	_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO projects (`+projectCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, COALESCE(NULLIF(?, ''), 'auto'), ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name, stage=excluded.stage, repo_url=excluded.repo_url, live_url=excluded.live_url,
		default_branch=excluded.default_branch, manifest_json=excluded.manifest_json,
		delivery=COALESCE(NULLIF(?, ''), projects.delivery),
		delivery_exclude_paths_json=CASE WHEN excluded.delivery_exclude_paths_json != '[]' THEN excluded.delivery_exclude_paths_json ELSE projects.delivery_exclude_paths_json END,
		live_check_json=CASE WHEN excluded.live_check_json != '' THEN excluded.live_check_json ELSE projects.live_check_json END,
		resume_json=CASE WHEN excluded.resume_json != '' THEN excluded.resume_json ELSE projects.resume_json END,
		wake_condition=excluded.wake_condition, last_touched_at=excluded.last_touched_at, updated_at=excluded.updated_at`),
		p.ID, p.Name, string(p.Stage), p.RepoURL, p.DefaultBranch, marshalJSON(p.Manifest), marshalJSON(p.Resume), p.WakeCondition, p.LastTouchedAt, p.CreatedAt, p.UpdatedAt, p.Delivery, marshalStringSlice(p.DeliveryExcludePaths), liveCheckJSON, p.LiveURL, p.Delivery)
	return err
}

func (s *Store) UpsertProject(ctx context.Context, p *Project) error {
	now := time.Now().UTC()
	if err := normalizeProject(p, now); err != nil {
		return err
	}
	if err := s.writeTx(ctx, func(tx *sql.Tx) error { return upsertProjectTx(ctx, tx, s, p) }); err != nil {
		return err
	}
	s.notify(ctx, PulseProjectUpdated, p.ID, p.ID)
	return nil
}

// CreateProject inserts a new Space only when its ID does not already exist.
// It never overwrites an existing Space manifest or MCP route ACL.
func (s *Store) CreateProject(ctx context.Context, p *Project) error {
	if p == nil {
		return fmt.Errorf("project is required")
	}
	if strings.TrimSpace(p.ID) == "" {
		return fmt.Errorf("project id is required")
	}
	now := time.Now().UTC()
	if err := normalizeProject(p, now); err != nil {
		return err
	}
	delivery := p.Delivery
	if strings.TrimSpace(string(delivery)) == "" {
		delivery = "auto"
	}
	liveCheckJSON := ""
	if p.LiveCheck != nil {
		liveCheckJSON = marshalJSON(p.LiveCheck)
	}
	res, err := s.exec(ctx, `INSERT INTO projects (`+projectCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
		p.ID, p.Name, string(p.Stage), p.RepoURL, p.DefaultBranch, marshalJSON(p.Manifest), marshalJSON(p.Resume), p.WakeCondition,
		p.LastTouchedAt, p.CreatedAt, p.UpdatedAt, delivery, marshalStringSlice(p.DeliveryExcludePaths), liveCheckJSON, p.LiveURL)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("Space %s already exists: %w", p.ID, ErrStateChanged)
	}
	s.notify(ctx, PulseProjectUpdated, p.ID, p.ID)
	return nil
}

// UpsertProjectWithOrderedEvents writes a Space and its ordered events in one transaction.
func (s *Store) UpsertProjectWithOrderedEvents(ctx context.Context, p *Project, events []OrderedEventInput) ([]OrderedEvent, error) {
	return s.upsertProjectWithEvents(ctx, p, events, nil)
}

// SaveLiveApp commits the stage and the Stream card together. Only the transition from
// no URL to a live URL produces a card, so deploy retries and redeploys do not add noise.
func (s *Store) SaveLiveApp(ctx context.Context, p *Project, event OrderedEventInput, origin *RunOrigin) error {
	var cards []runCardEntry
	if p.LiveURL != "" {
		cards = runCardEntries(origin, NewID(), RunCard{SpaceID: p.ID, State: "live", URL: p.LiveURL, Text: p.Name + " is live"})
	}
	_, err := s.upsertProjectWithEvents(ctx, p, []OrderedEventInput{event}, cards)
	return err
}

func (s *Store) upsertProjectWithEvents(ctx context.Context, p *Project, events []OrderedEventInput, cards []runCardEntry) ([]OrderedEvent, error) {
	now := time.Now().UTC()
	if err := normalizeProject(p, now); err != nil {
		return nil, err
	}
	var appended []OrderedEvent
	var inserted []runCardEntry
	if err := s.writeTx(ctx, func(tx *sql.Tx) error {
		if len(cards) != 0 {
			res, err := tx.ExecContext(ctx, s.rebind(`UPDATE projects SET live_url = ? WHERE id = ? AND live_url = ''`), p.LiveURL, p.ID)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n > 0 {
				for _, card := range cards {
					added, err := card.insert(ctx, func(ctx context.Context, query string, args ...any) (sql.Result, error) {
						return tx.ExecContext(ctx, s.rebind(query), args...)
					})
					if err != nil {
						return err
					}
					if added {
						inserted = append(inserted, card)
					}
				}
			}
		}
		if err := upsertProjectTx(ctx, tx, s, p); err != nil {
			return err
		}
		for _, in := range events {
			if strings.TrimSpace(in.SpaceID) == "" {
				in.SpaceID = p.ID
			}
			if len(in.Data) == 0 {
				switch in.Kind {
				case EventSpaceCreated:
					in.Data, _ = json.Marshal(p)
				case EventSpaceStage:
					in.Data, _ = json.Marshal(map[string]any{
						"space_id": p.ID, "stage": p.Stage, "stage_label": p.StageLabel, "project": p,
					})
				}
			}
			ev, err := s.appendOrderedEventTx(ctx, tx, in)
			if err != nil {
				return err
			}
			appended = append(appended, ev)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	for _, ev := range appended {
		s.emitOrderedPulse(ev)
	}
	for _, card := range inserted {
		s.notify(ctx, PulseStreamEvent, card.project, card.id)
	}
	s.notify(ctx, PulseProjectUpdated, p.ID, p.ID)
	return appended, nil
}

func (s *Store) SetProjectDelivery(ctx context.Context, id string, delivery DeliveryMode) (*Project, error) {
	if !delivery.Valid() {
		return nil, fmt.Errorf("delivery must be auto, manual, land, publish, deploy, or review")
	}
	res, err := s.exec(ctx, `UPDATE projects SET delivery=?, updated_at=? WHERE id=?`, delivery, time.Now().UTC(), id)
	if err := affectedStatus(res, err); errors.Is(err, ErrStateChanged) {
		return nil, sql.ErrNoRows
	} else if err != nil {
		return nil, err
	}
	s.notify(ctx, PulseProjectUpdated, id, id)
	return s.GetProject(ctx, id)
}

// UpdateProjectDeliveryPolicy updates the delivery mode, path exclusions, and live check together.
func (s *Store) UpdateProjectDeliveryPolicy(ctx context.Context, id string, delivery DeliveryMode, excludePaths []string, liveCheck *LiveCheck) (*Project, error) {
	p, err := s.GetProject(ctx, id)
	if err != nil {
		return nil, err
	}
	if delivery != "" {
		p.Delivery = delivery
	}
	p.DeliveryExcludePaths = append([]string(nil), excludePaths...)
	p.LiveCheck = liveCheck
	if err := s.UpsertProject(ctx, p); err != nil {
		return nil, err
	}
	return s.GetProject(ctx, id)
}

func (s *Store) GetProject(ctx context.Context, id string) (*Project, error) {
	return scanOne(s.queryRow(ctx, `SELECT `+projectCols+` FROM projects WHERE id = ?`, id), scanProject)
}

func (s *Store) ListProjects(ctx context.Context) ([]Project, error) {
	return queryAll(ctx, s, `SELECT `+projectCols+` FROM projects ORDER BY last_touched_at DESC`, scanProject)
}

func (s *Store) TouchProject(ctx context.Context, id string) error {
	now := time.Now().UTC()
	return s.execErr(ctx, `UPDATE projects SET last_touched_at = ?, updated_at = ? WHERE id = ?`, now, now, id)
}

func (s *Store) UpdateProjectStage(ctx context.Context, id string, stage ProjectStage, wakeCondition string) error {
	if !ValidStage(stage) {
		return fmt.Errorf("invalid Space stage: %q", stage)
	}
	stage = normalizeProjectStage(stage)
	now := time.Now().UTC()
	if err := s.execErr(ctx, `UPDATE projects SET stage = ?, live_url = CASE WHEN ? = 'live' THEN live_url ELSE '' END, wake_condition = ?, last_touched_at = ?, updated_at = ? WHERE id = ?`, string(stage), string(stage), wakeCondition, now, now, id); err != nil {
		return err
	}
	s.notify(ctx, PulseProjectUpdated, id, id)
	return nil
}

func (s *Store) UpdateProjectResume(ctx context.Context, projectID string, resume ProjectResume) error {
	if strings.TrimSpace(projectID) == "" {
		return nil
	}
	setDefault(&resume.UpdatedAt, time.Now().UTC())
	if err := s.execErr(ctx, `UPDATE projects SET resume_json = ?, updated_at = ? WHERE id = ?`, marshalJSON(resume), resume.UpdatedAt, projectID); err != nil {
		return err
	}
	s.notify(ctx, PulseProjectUpdated, projectID, projectID)
	return nil
}

// --- Tasks & Task Edges ---

const taskCols = `id, project_id, title, brief, kind, status, priority, claimed_by_run_id, card_json, created_at, updated_at`

func scanTask(r rowScanner) (Task, error) {
	var t Task
	var kind, status, cardJSON string
	if err := r.Scan(&t.ID, &t.ProjectID, &t.Title, &t.Brief, &kind, &status, &t.Priority, &t.ClaimedByRunID, &cardJSON, &t.CreatedAt, &t.UpdatedAt); err != nil {
		return t, err
	}
	t.Kind, t.Status, t.Card = TaskKind(kind), TaskStatus(status), unmarshalPtr[InboxCard](cardJSON)
	return t, nil
}

func (s *Store) CreateTask(ctx context.Context, t *Task) error {
	now := time.Now().UTC()
	setDefault(&t.ID, NewID())
	setDefault(&t.Kind, TaskKindWork)
	setDefault(&t.Status, TaskStatusReady)
	setDefault(&t.Priority, 50)
	t.CreatedAt, t.UpdatedAt = now, now
	if err := s.execErr(ctx, `INSERT INTO tasks (`+taskCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.ProjectID, t.Title, t.Brief, string(t.Kind), string(t.Status), t.Priority, t.ClaimedByRunID, marshalJSON(t.Card), t.CreatedAt, t.UpdatedAt); err != nil {
		return err
	}
	for _, dep := range t.DependsOn {
		if err := s.execErr(ctx, `INSERT INTO task_edges (task_id, depends_on_task_id) VALUES (?, ?) ON CONFLICT DO NOTHING`, t.ID, dep); err != nil {
			return err
		}
	}
	if isInboxTask(t) {
		s.notify(ctx, PulseInboxUpdated, t.ProjectID, t.ID)
	}
	return nil
}

func (s *Store) UpdateTask(ctx context.Context, t *Task) error {
	t.UpdatedAt = time.Now().UTC()
	if err := s.execErr(ctx, `UPDATE tasks SET title=?, brief=?, kind=?, status=?, priority=?, claimed_by_run_id=?, card_json=?, updated_at=? WHERE id=?`,
		t.Title, t.Brief, string(t.Kind), string(t.Status), t.Priority, t.ClaimedByRunID, marshalJSON(t.Card), t.UpdatedAt, t.ID); err != nil {
		return err
	}
	if isInboxTask(t) {
		s.notify(ctx, PulseInboxUpdated, t.ProjectID, t.ID)
	}
	return nil
}

func (s *Store) GetTask(ctx context.Context, id string) (*Task, error) {
	t, err := scanOne(s.queryRow(ctx, `SELECT `+taskCols+` FROM tasks WHERE id = ?`, id), scanTask)
	if err == nil {
		t.DependsOn, _ = queryAll(ctx, s, `SELECT depends_on_task_id FROM task_edges WHERE task_id = ?`, scanString, t.ID)
	}
	return t, err
}

func (s *Store) ListTasks(ctx context.Context, projectID string, status TaskStatus) ([]Task, error) {
	out, err := queryFiltered(ctx, s, `SELECT `+taskCols+` FROM tasks`, `ORDER BY priority ASC, created_at DESC`, 0, scanTask,
		filterCond{"project_id = ?", projectID, projectID != ""}, filterCond{"status = ?", string(status), status != ""})
	for i := range out {
		out[i].DependsOn, _ = queryAll(ctx, s, `SELECT depends_on_task_id FROM task_edges WHERE task_id = ?`, scanString, out[i].ID)
	}
	return out, err
}

func (s *Store) ListReadyTasks(ctx context.Context, projectID string) ([]Task, error) {
	const base = `SELECT t.id, t.project_id, t.title, t.brief, t.kind, t.status, t.priority, t.claimed_by_run_id, t.card_json, t.created_at, t.updated_at FROM tasks t WHERE t.status = 'ready' AND NOT EXISTS (SELECT 1 FROM task_edges e JOIN tasks d ON d.id = e.depends_on_task_id WHERE e.task_id = t.id AND d.status <> 'done')`
	return queryFiltered(ctx, s, base, `ORDER BY t.priority ASC, t.created_at ASC`, 0, scanTask, filterCond{"t.project_id = ?", projectID, projectID != ""})
}

func (s *Store) ListInboxTasks(ctx context.Context, includeResolved bool) ([]Task, error) {
	return queryFiltered(ctx, s, `SELECT `+taskCols+` FROM tasks WHERE card_json <> ''`, `ORDER BY priority ASC, created_at DESC`, 0, scanTask, filterCond{"status = 'waiting_human'", nil, !includeResolved})
}

// --- Events (Append-Only WAL) ---

const eventCols = `id, session_id, parent_event_id, project_id, run_id, kind, payload_json, compiled, created_at`

func scanEvent(r rowScanner) (Event, error) {
	var ev Event
	var kind, payload string
	if err := r.Scan(&ev.ID, &ev.SessionID, &ev.ParentEventID, &ev.ProjectID, &ev.RunID, &kind, &payload, &ev.Compiled, &ev.CreatedAt); err != nil {
		return ev, err
	}
	ev.Kind, ev.Payload = EventKind(kind), json.RawMessage(payload)
	return ev, nil
}

func (s *Store) AppendEvent(ctx context.Context, ev *Event) error {
	setDefault(&ev.ID, NewID())
	setDefault(&ev.CreatedAt, time.Now().UTC())
	if len(ev.Payload) == 0 {
		ev.Payload = json.RawMessage(`{}`)
	}
	if err := s.execErr(ctx, `INSERT INTO events (`+eventCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.ID, ev.SessionID, ev.ParentEventID, ev.ProjectID, ev.RunID, string(ev.Kind), string(ev.Payload), ev.Compiled, ev.CreatedAt); err != nil {
		return err
	}
	s.notify(ctx, PulseStreamEvent, ev.ProjectID, ev.ID)
	return nil
}

// ConversationKinds are the events a conversation shows and the chat model reads. Work
// progress (agent.*, result.*) belongs to the agent view and the work cards, not here.
var ConversationKinds = []EventKind{EventUserMsg, EventAssistantMsg, EventRunCard, EventLocalCmd, EventTurnError}

// ListEvents returns the latest conversation events of one place, oldest first. A place is a
// Space, or the global Stream when projectID is empty. Places never mix.
func (s *Store) ListEvents(ctx context.Context, projectID string, limit int) ([]Event, error) {
	if limit <= 0 {
		limit = 50
	}
	kinds := make([]string, len(ConversationKinds))
	for i, k := range ConversationKinds {
		kinds[i] = "'" + string(k) + "'"
	}
	out, err := queryFiltered(ctx, s, `SELECT `+eventCols+` FROM events`, `ORDER BY created_at DESC, id DESC`, limit, scanEvent,
		filterCond{"project_id = ?", projectID, true}, filterCond{"kind IN (" + strings.Join(kinds, ", ") + ")", nil, true})
	slices.Reverse(out)
	return out, err
}

func (s *Store) ListUncompiledEvents(ctx context.Context, projectID string, limit int) ([]Event, error) {
	if limit <= 0 {
		limit = 100
	}
	return queryFiltered(ctx, s, `SELECT `+eventCols+` FROM events WHERE compiled = FALSE`, `ORDER BY created_at ASC`, limit, scanEvent, filterCond{"project_id = ?", projectID, projectID != ""})
}

func (s *Store) MarkEventsCompiled(ctx context.Context, ids []string) error {
	for _, id := range ids {
		if err := s.execErr(ctx, `UPDATE events SET compiled = TRUE WHERE id = ?`, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ListScopesWithUncompiledEvents(ctx context.Context, threshold int) ([]string, error) {
	if threshold <= 0 {
		threshold = DefaultAutoCompactThreshold
	}
	return queryAll(ctx, s, `SELECT project_id, COUNT(*) AS cnt FROM events WHERE compiled = FALSE GROUP BY project_id HAVING COUNT(*) >= ? ORDER BY cnt DESC`,
		func(r rowScanner) (string, error) {
			var pid string
			var cnt int
			return pid, r.Scan(&pid, &cnt)
		}, threshold)
}

func (s *Store) DeleteLastStreamTurn(ctx context.Context, projectID string) (int, error) {
	type pair struct {
		id   string
		kind EventKind
	}
	recent, err := queryAll(ctx, s, `SELECT id, kind FROM events WHERE project_id = ? AND kind IN (?, ?) ORDER BY created_at DESC, id DESC LIMIT 2`,
		func(r rowScanner) (pair, error) {
			var p pair
			return p, r.Scan(&p.id, &p.kind)
		},
		projectID, string(EventUserMsg), string(EventAssistantMsg))
	if err != nil || len(recent) == 0 {
		return 0, err
	}
	toDelete := []string{recent[0].id}
	if recent[0].kind == EventAssistantMsg && len(recent) > 1 && recent[1].kind == EventUserMsg {
		toDelete = append(toDelete, recent[1].id)
	}
	removed := 0
	for _, id := range toDelete {
		if s.execErr(ctx, `DELETE FROM events WHERE id = ?`, id) == nil {
			removed++
		}
	}
	if removed > 0 {
		s.notify(ctx, PulseStreamEvent, projectID, "")
	}
	return removed, nil
}

// --- Claims & Vectors ---

func encodeVector(v []float32) []byte {
	if len(v) == 0 {
		return nil
	}
	b := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(f))
	}
	return b
}

func decodeVector(b []byte) []float32 {
	if len(b) == 0 || len(b)%4 != 0 {
		return nil
	}
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return v
}

func cosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		fa, fb := float64(a[i]), float64(b[i])
		dot, normA, normB = dot+fa*fb, normA+fa*fa, normB+fb*fb
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

const claimCols = `id, scope, layer, statement, provenance_json, status, superseded_by, confidence, verify_cmd, expires_at, embedding, created_at, updated_at, author, about_json, model`

func scanClaim(r rowScanner) (Claim, error) {
	var c Claim
	var layer, prov, status, about string
	var emb []byte
	if err := r.Scan(&c.ID, &c.Scope, &layer, &c.Statement, &prov, &status, &c.SupersededBy, &c.Confidence, &c.VerifyCmd, &c.ExpiresAt, &emb, &c.CreatedAt, &c.UpdatedAt, &c.Author, &about, &c.Model); err != nil {
		return c, err
	}
	c.Scope = canonicalClaimScope(c.Scope)
	c.Layer, c.Status, c.Embedding = ClaimLayer(layer), ClaimStatus(status), decodeVector(emb)
	unmarshalInto(prov, &c.Provenance)
	unmarshalInto(about, &c.About)
	return c, nil
}

func (s *Store) CreateClaim(ctx context.Context, c *Claim) error {
	now := time.Now().UTC()
	setDefault(&c.ID, NewID())
	c.Scope = defaultStr(canonicalClaimScope(c.Scope), "global")
	setDefault(&c.Layer, LayerWorldFact)
	setDefault(&c.Status, ClaimActive)
	if c.Confidence <= 0 {
		c.Confidence = 0.8
	}
	c.Statement, c.CreatedAt, c.UpdatedAt = c.Statement[:min(len(c.Statement), 500)], now, now
	c.About = cleanAbout(c.About, c.Scope)
	return s.execErr(ctx, `INSERT INTO claims (`+claimCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Scope, string(c.Layer), c.Statement, marshalJSON(c.Provenance), string(c.Status), c.SupersededBy, c.Confidence, c.VerifyCmd, c.ExpiresAt, encodeVector(c.Embedding), c.CreatedAt, c.UpdatedAt, c.Author, marshalJSON(c.About), c.Model)
}

// ClaimFilter narrows a message board query by scope, author, model or limit.
type ClaimFilter struct {
	Scope      string
	Author     string
	Model      string
	ActiveOnly bool
	Limit      int
}

func (s *Store) ListClaims(ctx context.Context, scope string, activeOnly bool) ([]Claim, error) {
	return s.ListClaimsFiltered(ctx, ClaimFilter{Scope: scope, ActiveOnly: activeOnly})
}

func (s *Store) ListClaimsFiltered(ctx context.Context, f ClaimFilter) ([]Claim, error) {
	q := `SELECT ` + claimCols + ` FROM claims WHERE 1 = 1`
	var args []any
	if canonical, legacy := claimScopePair(f.Scope); canonical != "" {
		q += ` AND scope IN (?, ?)`
		args = append(args, canonical, legacy)
	}
	if f.ActiveOnly {
		q += ` AND status = 'active'`
	}
	if author := strings.TrimSpace(f.Author); author != "" {
		q += ` AND author = ?`
		args = append(args, author)
	}
	if model := strings.TrimSpace(f.Model); model != "" {
		q += ` AND model = ?`
		args = append(args, model)
	}
	q += ` ORDER BY updated_at DESC, confidence DESC`
	if f.Limit > 0 {
		q += ` LIMIT ?`
		args = append(args, f.Limit)
	}
	return queryAll(ctx, s, q, scanClaim, args...)
}

func (s *Store) SearchClaims(ctx context.Context, scope, query string, queryVec []float32, limit int) ([]Claim, error) {
	return s.searchClaimsRRF(ctx, scope, query, queryVec, limit)
}

func (s *Store) UpdateClaimStatus(ctx context.Context, id string, status ClaimStatus) error {
	return s.execErr(ctx, `UPDATE claims SET status = ?, updated_at = ? WHERE id = ?`, string(status), time.Now().UTC(), id)
}

func (s *Store) UpdateClaimEmbedding(ctx context.Context, id string, vec []float32) error {
	return s.execErr(ctx, `UPDATE claims SET embedding = ?, updated_at = ? WHERE id = ?`, encodeVector(vec), time.Now().UTC(), id)
}

// --- Compiled Contexts ---

func (s *Store) UpsertCompiledContext(ctx context.Context, cc *CompiledContext) error {
	setDefault(&cc.CompiledAt, time.Now().UTC())
	return s.execErr(ctx, `INSERT INTO compiled_contexts (scope, version, packet_markdown, token_count, last_event_id, compiled_at) VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(scope) DO UPDATE SET version=excluded.version, packet_markdown=excluded.packet_markdown, token_count=excluded.token_count, last_event_id=excluded.last_event_id, compiled_at=excluded.compiled_at`,
		cc.Scope, cc.Version, cc.PacketMarkdown, cc.TokenCount, cc.LastEventID, cc.CompiledAt)
}

func (s *Store) GetCompiledContext(ctx context.Context, scope string) (*CompiledContext, error) {
	return scanOne(s.queryRow(ctx, `SELECT scope, version, packet_markdown, token_count, last_event_id, compiled_at FROM compiled_contexts WHERE scope = ?`, scope),
		func(r rowScanner) (CompiledContext, error) {
			var cc CompiledContext
			return cc, r.Scan(&cc.Scope, &cc.Version, &cc.PacketMarkdown, &cc.TokenCount, &cc.LastEventID, &cc.CompiledAt)
		})
}

// --- Runs ---

const runCols = `id, task_id, project_id, engine, tank_id, role, model, route_reason, worker_driver, status, steps, input_tokens, cached_tokens, output_tokens, cost_usd, budget_json, verdict_json, started_at, finished_at, brief, status_reason, status_actor, status_changed_at, trace_id, mode, origin_json`

func scanRun(r rowScanner) (Run, error) {
	var run Run
	var budgetJSON, verdictJSON, originJSON string
	if err := r.Scan(&run.ID, &run.TaskID, &run.ProjectID, &run.Engine, &run.TankID, &run.Role, &run.Model, &run.RouteReason, &run.WorkerDriver, &run.Status, &run.Steps, &run.InputTokens, &run.CachedTokens, &run.OutputTokens, &run.CostUSD, &budgetJSON, &verdictJSON, &run.StartedAt, &run.FinishedAt, &run.Brief, &run.StatusReason, &run.StatusActor, &run.StatusChangedAt, &run.TraceID, &run.Mode, &originJSON); err != nil {
		return run, err
	}
	unmarshalInto(budgetJSON, &run.Budget)
	run.Verdict = unmarshalPtr[RunVerdict](verdictJSON)
	run.Origin = unmarshalPtr[RunOrigin](originJSON)
	if run.Status == "failed" || run.Status == "timed_out" {
		run.Error = run.StatusReason
		if run.Verdict != nil {
			run.Error = defaultStr(run.Verdict.Error, defaultStr(run.Verdict.Summary, run.Error))
		}
		run.Error = defaultStr(run.Error, "Pantheon could not finish this build.")
	}
	return run, nil
}

func (s *Store) UpsertRun(ctx context.Context, r *Run) error {
	setDefault(&r.ID, NewID())
	now := time.Now().UTC()
	setDefault(&r.StartedAt, now)
	setTerminalStatusMetadata(r.Status, "run", &r.StatusReason, &r.StatusActor, &r.StatusChangedAt, now)
	res, err := s.exec(ctx, `INSERT INTO runs (`+runCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
		role=CASE WHEN excluded.role != '' THEN excluded.role ELSE runs.role END,
		model=CASE WHEN excluded.model != '' THEN excluded.model ELSE runs.model END,
		route_reason=CASE WHEN excluded.route_reason != '' THEN excluded.route_reason ELSE runs.route_reason END,
		status=excluded.status, steps=(SELECT COUNT(*) FROM run_steps WHERE run_id=runs.id), input_tokens=excluded.input_tokens, cached_tokens=excluded.cached_tokens,
		output_tokens=excluded.output_tokens, cost_usd=excluded.cost_usd, verdict_json=excluded.verdict_json, finished_at=excluded.finished_at,
		status_reason=excluded.status_reason, status_actor=excluded.status_actor, status_changed_at=excluded.status_changed_at
		WHERE runs.status NOT IN ('cancelled', 'timed_out', 'failed', 'succeeded')`,
		r.ID, r.TaskID, r.ProjectID, r.Engine, r.TankID, r.Role, r.Model, r.RouteReason, r.WorkerDriver, r.Status, r.Steps, r.InputTokens, r.CachedTokens, r.OutputTokens, r.CostUSD, marshalJSON(r.Budget), marshalJSON(r.Verdict), r.StartedAt, r.FinishedAt, r.Brief, r.StatusReason, r.StatusActor, r.StatusChangedAt, r.TraceID, defaultRunMode(r.Mode), marshalJSON(r.Origin))
	if err := affectedStatus(res, err); err != nil {
		return err
	}
	s.notify(ctx, PulseRunUpdated, r.ProjectID, r.ID)
	return nil
}

// SetRunTokenTotals records cumulative usage without changing run status.
func (s *Store) SetRunTokenTotals(ctx context.Context, runID, projectID string, input, cached, output int) error {
	res, err := s.exec(ctx, `UPDATE runs SET input_tokens=?, cached_tokens=?, output_tokens=?
		WHERE id=? AND status IN ('queued', 'running', 'cancelled')
		AND (input_tokens != ? OR cached_tokens != ? OR output_tokens != ?)`,
		input, cached, output, runID, input, cached, output)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		s.notify(ctx, PulseRunUpdated, projectID, runID)
	}
	return nil
}

// FinalizeRun updates an active run without recreating a deleted row.
func (s *Store) FinalizeRun(ctx context.Context, r *Run) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE runs SET role=?, model=?, route_reason=?, status=?,
			steps=(SELECT COUNT(*) FROM run_steps WHERE run_id=runs.id), input_tokens=?, cached_tokens=?, output_tokens=?,
			cost_usd=?, verdict_json=?, finished_at=?, status_reason=?, status_actor=?, status_changed_at=?
			WHERE id=? AND status IN ('queued', 'running')`),
			r.Role, r.Model, r.RouteReason, r.Status, r.InputTokens, r.CachedTokens, r.OutputTokens,
			r.CostUSD, marshalJSON(r.Verdict), r.FinishedAt, r.StatusReason, r.StatusActor, r.StatusChangedAt, r.ID)
		if err := affectedStatus(res, err); err != nil || r.Status != "timed_out" {
			return err
		}
		_, err = tx.ExecContext(ctx, s.rebind(`UPDATE forge_changes SET status='failed', summary=?, status_reason=?,
			status_actor='system', status_changed_at=?, updated_at=? WHERE run_id=? AND status='forging'`),
			r.StatusReason, r.StatusReason, r.FinishedAt, r.FinishedAt, r.ID)
		return err
	})
	if err != nil {
		return err
	}
	s.notify(ctx, PulseRunUpdated, r.ProjectID, r.ID)
	if r.Status == "timed_out" {
		s.notify(ctx, PulseForgeUpdated, r.ProjectID, "chg-"+r.ID)
	}
	s.recordRunLessonByIDBestEffort(ctx, r.ID)
	if r.Status == "timed_out" {
		s.recordForgeLessonByRunBestEffort(ctx, r.ID)
	}
	return nil
}

func (s *Store) ReserveQueuedRun(ctx context.Context, r *Run) error {
	return s.execErr(ctx, `INSERT INTO runs (id, task_id, project_id, engine, tank_id, role, model, route_reason, worker_driver, status, budget_json, started_at, brief, trace_id, mode, origin_json) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
		r.ID, r.TaskID, r.ProjectID, r.Engine, r.TankID, r.Role, r.Model, r.RouteReason, r.WorkerDriver, marshalJSON(r.Budget), r.StartedAt, r.Brief, r.TraceID, defaultRunMode(r.Mode), marshalJSON(r.Origin))
}

func defaultRunMode(mode string) string {
	if mode == "" {
		return "bundle"
	}
	return mode
}

func (s *Store) SetRunMode(ctx context.Context, id, mode string) error {
	return affectedStatus(s.exec(ctx, `UPDATE runs SET mode=? WHERE id=? AND status IN ('queued', 'running')`, mode, id))
}

func (s *Store) SetRunModeAndBudget(ctx context.Context, id, mode string, budget RunBudget) error {
	return affectedStatus(s.exec(ctx, `UPDATE runs SET mode=?, budget_json=? WHERE id=? AND status IN ('queued', 'running')`, mode, marshalJSON(budget), id))
}

func (s *Store) ActivateQueuedRun(ctx context.Context, id string) error {
	return affectedStatus(s.exec(ctx, `UPDATE runs SET status='running' WHERE id=? AND status='queued'`, id))
}

func (s *Store) GetRun(ctx context.Context, id string) (*Run, error) {
	return scanOne(s.queryRow(ctx, `SELECT `+runCols+` FROM runs WHERE id = ?`, id), scanRun)
}

func (s *Store) ListRuns(ctx context.Context, projectID string, limit int) ([]Run, error) {
	if limit <= 0 {
		limit = 30
	}
	return queryFiltered(ctx, s, `SELECT `+runCols+` FROM runs`, `ORDER BY started_at DESC`, limit, scanRun, filterCond{"project_id = ?", projectID, projectID != ""})
}

func (s *Store) CancelRun(ctx context.Context, id, reason string) (*Run, error) {
	run, err := s.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	reason, now := statusReasonSentence(reason, "Cancelled by you."), time.Now().UTC()
	verdict := marshalJSON(&RunVerdict{Summary: reason, Error: reason})
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		// Finalization records the run verdict before publishing its Forge change.
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE runs SET status='cancelled', finished_at=?, verdict_json=?, status_reason=?, status_actor='user', status_changed_at=? WHERE id=? AND (status IN ('queued', 'running') OR (status IN ('failed', 'succeeded') AND EXISTS (SELECT 1 FROM forge_changes WHERE run_id=runs.id AND status='forging')))`), now, verdict, reason, now, id)
		if err := affectedStatus(res, err); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.rebind(`UPDATE forge_changes SET prev_status=status, status='abandoned', status_reason=?, status_actor='user', status_changed_at=?, updated_at=? WHERE run_id=? AND status NOT IN ('abandoned', 'landed')`), reason, now, now, id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE run_steps SET status='cancelled', finished_at=?, summary=? WHERE run_id=? AND finished_at IS NULL AND status='running'`), now, reason, id); err != nil {
			return err
		}
		if _, err := s.resolveTasksForForgeChange(ctx, tx, run.ProjectID, id, "", "cancelled", now); err != nil {
			return err
		}
		return s.queueRunCancellation(ctx, tx, id)
	})
	if errors.Is(err, ErrStateChanged) {
		return s.GetRun(ctx, id)
	}
	if err != nil {
		return nil, err
	}
	s.notify(ctx, PulseRunUpdated, run.ProjectID, id)
	s.notify(ctx, PulseForgeUpdated, run.ProjectID, "chg-"+id)
	s.notify(ctx, PulseRunStep, run.ProjectID, id)
	s.notify(ctx, PulseInboxUpdated, run.ProjectID, "")
	readCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer stop()
	out, err := s.GetRun(readCtx, id)
	if err == nil {
		// A cancellation is not a judgment on the change, and Code Mode can cancel runs,
		// so it never records a negative Forge lesson. Only a human discard does.
		s.recordRunLessonBestEffort(readCtx, out)
	}
	return out, err
}

func (s *Store) ReconcileStaleRuns(ctx context.Context, maxAge time.Duration) (int64, error) {
	if maxAge <= 0 {
		maxAge = 20 * time.Minute
	}
	now := time.Now().UTC()
	verdictJSON := marshalJSON(&RunVerdict{Success: false, Summary: "run timed out during stale run reconciliation", Error: "stale run exceeded maximum wall time"})
	cutoff := now.Add(-maxAge)
	res, err := s.exec(ctx, `UPDATE runs SET status='timed_out', finished_at=?, status_changed_at=?, status_actor='system', status_reason='Pantheon stopped this build after the time limit.', verdict_json=CASE WHEN verdict_json='' THEN ? ELSE verdict_json END WHERE status IN ('running', 'queued') AND started_at < ? AND NOT EXISTS (SELECT 1 FROM agents a WHERE a.id = runs.id AND a.status = 'running' AND a.lease_until > ?) AND NOT EXISTS (SELECT 1 FROM run_steps rs WHERE rs.run_id = runs.id AND COALESCE(rs.finished_at, rs.started_at) > ?)`, now, now, verdictJSON, cutoff, now, cutoff)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err == nil && n > 0 {
		s.notify(ctx, PulseRunUpdated, "", "")
	}
	return n, err
}

// --- Artifacts ---

const artifactCols = `id, project_id, run_id, filename, mime_type, size_bytes, sha256, storage_path, created_at`

func defaultFilenameForMime(rawID, mimeType string) string {
	for _, m := range [][2]string{{"json", ".json"}, {"markdown", ".md"}, {"csv", ".csv"}, {"html", ".html"}, {"png", ".png"}, {"jpeg", ".jpg"}, {"jpg", ".jpg"}, {"webp", ".webp"}, {"pdf", ".pdf"}} {
		if strings.Contains(mimeType, m[0]) {
			return "artifact-" + rawID + m[1]
		}
	}
	if strings.HasPrefix(mimeType, "text/") {
		return "artifact-" + rawID + ".txt"
	}
	return "artifact-" + rawID + ".bin"
}

func scanArtifact(r rowScanner) (Artifact, error) {
	var a Artifact
	if err := r.Scan(&a.ID, &a.ProjectID, &a.RunID, &a.Filename, &a.MimeType, &a.SizeBytes, &a.SHA256, &a.StoragePath, &a.CreatedAt); err != nil {
		return a, err
	}
	setDefault(&a.ContentType, a.MimeType)
	if rawID := strings.TrimPrefix(a.ID, "artifact://"); rawID != "" {
		a.DownloadURL = "/api/v1/artifacts/" + rawID + "/download"
		setDefault(&a.Filename, defaultFilenameForMime(rawID, a.MimeType))
	}
	return a, nil
}

func (s *Store) SaveArtifact(ctx context.Context, runID, mimeType string, data []byte) (*Artifact, error) {
	return s.SaveFileArtifact(ctx, "", runID, "", mimeType, data)
}

func (s *Store) SaveFileArtifact(ctx context.Context, projectID, runID, filename, mimeType string, data []byte) (*Artifact, error) {
	return s.saveFileArtifact(ctx, NewID(), projectID, runID, filename, mimeType, data, false)
}

// SaveRunOutputArtifact preserves the first artifact for an output slot across finalization retries.
func (s *Store) SaveRunOutputArtifact(ctx context.Context, projectID, runID, slot, filename, mimeType string, data []byte) (*Artifact, error) {
	rawID := "run-output-" + sha256Hex([]byte(runID+"\x00"+slot))
	if artifact, err := s.GetArtifactMeta(ctx, rawID); !errors.Is(err, sql.ErrNoRows) {
		return artifact, err
	}
	return s.saveFileArtifact(ctx, rawID, projectID, runID, filename, mimeType, data, true)
}

func (s *Store) saveFileArtifact(ctx context.Context, rawID, projectID, runID, filename, mimeType string, data []byte, stable bool) (*Artifact, error) {
	mimeType = defaultStr(mimeType, "application/octet-stream")
	cleanName := filepath.Base(strings.ReplaceAll(strings.TrimSpace(filename), "\\", "/"))
	if cleanName == "." || cleanName == "/" || cleanName == ".." || cleanName == "" {
		cleanName = defaultFilenameForMime(rawID, mimeType)
	} else {
		cleanName = strings.Map(func(r rune) rune {
			if r < 32 || r == '"' || r == '\r' || r == '\n' {
				return '_'
			}
			return r
		}, cleanName)
	}
	path := filepath.Join(s.artifactDir, rawID)
	if stable {
		if err := writeRunOutputFile(path, data); err != nil {
			return nil, fmt.Errorf("write run output file: %w", err)
		}
		var err error
		data, err = os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read run output file: %w", err)
		}
	} else if err := os.WriteFile(path, data, 0o640); err != nil {
		return nil, fmt.Errorf("write artifact file: %w", err)
	}
	a := &Artifact{
		ID: "artifact://" + rawID, ProjectID: strings.TrimSpace(projectID), RunID: strings.TrimSpace(runID),
		Filename: cleanName, MimeType: mimeType, ContentType: mimeType, SizeBytes: int64(len(data)),
		SHA256: sha256Hex(data), DownloadURL: "/api/v1/artifacts/" + rawID + "/download", StoragePath: path, CreatedAt: time.Now().UTC(),
	}
	q := `INSERT INTO artifacts (` + artifactCols + `) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	if stable {
		q += ` ON CONFLICT(id) DO NOTHING`
	}
	if err := s.execErr(ctx, q, a.ID, a.ProjectID, a.RunID, a.Filename, a.MimeType, a.SizeBytes, a.SHA256, a.StoragePath, a.CreatedAt); err != nil {
		return nil, err
	}
	if stable {
		return s.GetArtifactMeta(ctx, a.ID)
	}
	return a, nil
}

func writeRunOutputFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".run-output-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	if err := os.Link(f.Name(), path); !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

func (s *Store) GetArtifactMeta(ctx context.Context, id string) (*Artifact, error) {
	if !strings.HasPrefix(id, "artifact://") {
		id = "artifact://" + id
	}
	return scanOne(s.queryRow(ctx, `SELECT `+artifactCols+` FROM artifacts WHERE id = ?`, id), scanArtifact)
}

func (s *Store) ListArtifacts(ctx context.Context, projectID string, limit int) ([]Artifact, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	pid := strings.TrimSpace(projectID)
	return queryFiltered(ctx, s, `SELECT `+artifactCols+` FROM artifacts`, `ORDER BY created_at DESC, id DESC`, limit, scanArtifact, filterCond{"project_id = ?", pid, pid != ""})
}

func (s *Store) ReadArtifact(ctx context.Context, id string, offset, limit int) (*Artifact, []byte, error) {
	a, err := s.GetArtifactMeta(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	data, err := os.ReadFile(a.StoragePath)
	if err != nil {
		return nil, nil, err
	}
	if offset = max(offset, 0); offset > len(data) {
		return a, []byte{}, nil
	}
	end := len(data)
	if limit > 0 {
		end = min(offset+limit, end)
	}
	return a, data[offset:end], nil
}

// --- Recipes, Tanks, Usage, Evaluations, Policies, Scoreboard, Steps, Steers, Meta & Push ---

func (s *Store) ListRecipes(ctx context.Context, approvedOnly bool) ([]Recipe, error) {
	return queryFiltered(ctx, s, `SELECT id, name, scope, description, typescript_sig, code_js, success_count, approved, created_at, updated_at FROM recipes`,
		`ORDER BY success_count DESC, name ASC`, 0, func(r rowScanner) (Recipe, error) {
			var rec Recipe
			return rec, r.Scan(&rec.ID, &rec.Name, &rec.Scope, &rec.Description, &rec.TypeScriptSig, &rec.CodeJS, &rec.SuccessCount, &rec.Approved, &rec.CreatedAt, &rec.UpdatedAt)
		}, filterCond{"approved = TRUE", nil, approvedOnly})
}

func (s *Store) UpsertTank(ctx context.Context, t *Tank) error {
	setDefault(&t.ID, NewID())
	return s.execErr(ctx, `INSERT INTO tanks (id, logical_model, engine_adapter, endpoint, provider_secret_ref, cost_tier, window_type, remaining_pct, reset_at, priority, enabled) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET logical_model=excluded.logical_model, engine_adapter=excluded.engine_adapter, endpoint=excluded.endpoint, provider_secret_ref=excluded.provider_secret_ref, cost_tier=excluded.cost_tier, window_type=excluded.window_type, remaining_pct=excluded.remaining_pct, reset_at=excluded.reset_at, priority=excluded.priority, enabled=excluded.enabled`,
		t.ID, t.LogicalModel, t.EngineAdapter, t.Endpoint, t.ProviderSecretRef, t.CostTier, t.WindowType, t.RemainingPct, t.ResetAt, t.Priority, t.Enabled)
}

func (s *Store) ListTanks(ctx context.Context) ([]Tank, error) {
	return queryAll(ctx, s, `SELECT id, logical_model, engine_adapter, endpoint, provider_secret_ref, cost_tier, window_type, remaining_pct, reset_at, priority, enabled FROM tanks ORDER BY priority ASC, id ASC`,
		func(r rowScanner) (Tank, error) {
			var t Tank
			return t, r.Scan(&t.ID, &t.LogicalModel, &t.EngineAdapter, &t.Endpoint, &t.ProviderSecretRef, &t.CostTier, &t.WindowType, &t.RemainingPct, &t.ResetAt, &t.Priority, &t.Enabled)
		})
}

func (s *Store) RecordTankUsage(ctx context.Context, model string, inputTok, cachedTok, outputTok int, costUSD float64) error {
	if strings.TrimSpace(model) == "" {
		return nil
	}
	inputTok = max(inputTok, 0)
	cachedTok = min(max(cachedTok, 0), inputTok)
	return s.execErr(ctx, `INSERT INTO tank_usage (logical_model, requests, input_tokens, cached_tokens, output_tokens, cost_usd, updated_at) VALUES (?, 1, ?, ?, ?, ?, ?) ON CONFLICT(logical_model) DO UPDATE SET requests=tank_usage.requests+1, input_tokens=tank_usage.input_tokens+excluded.input_tokens, cached_tokens=tank_usage.cached_tokens+excluded.cached_tokens, output_tokens=tank_usage.output_tokens+excluded.output_tokens, cost_usd=tank_usage.cost_usd+excluded.cost_usd, updated_at=excluded.updated_at`,
		model, inputTok, cachedTok, outputTok, costUSD, time.Now().UTC())
}

func (s *Store) ListTankUsage(ctx context.Context) ([]TankUsage, error) {
	return queryAll(ctx, s, `SELECT logical_model, requests, input_tokens, cached_tokens, output_tokens, cost_usd, updated_at FROM tank_usage ORDER BY requests DESC, logical_model ASC`,
		func(r rowScanner) (TankUsage, error) {
			var u TankUsage
			return u, r.Scan(&u.LogicalModel, &u.Requests, &u.InputTokens, &u.CachedTokens, &u.OutputTokens, &u.CostUSD, &u.UpdatedAt)
		})
}

func (s *Store) CreateEvaluation(ctx context.Context, e *Evaluation) error {
	setDefault(&e.ID, NewID())
	setDefault(&e.CreatedAt, time.Now().UTC())
	return s.execErr(ctx, `INSERT INTO evaluations (id, task_id, project_id, category, champion_run_id, challenger_run_id, champion_sensors_ok, challenger_sensors_ok, human_winner, notes, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ID, e.TaskID, e.ProjectID, e.Category, e.ChampionRunID, e.ChallengerRunID, e.ChampionSensorsOK, e.ChallengerSensorsOK, e.HumanWinner, e.Notes, e.CreatedAt)
}

func (s *Store) ListEvaluations(ctx context.Context, projectID string) ([]Evaluation, error) {
	return queryFiltered(ctx, s, `SELECT id, task_id, project_id, category, champion_run_id, challenger_run_id, champion_sensors_ok, challenger_sensors_ok, human_winner, notes, created_at FROM evaluations`,
		`ORDER BY created_at DESC`, 0, func(r rowScanner) (Evaluation, error) {
			var e Evaluation
			return e, r.Scan(&e.ID, &e.TaskID, &e.ProjectID, &e.Category, &e.ChampionRunID, &e.ChallengerRunID, &e.ChampionSensorsOK, &e.ChallengerSensorsOK, &e.HumanWinner, &e.Notes, &e.CreatedAt)
		}, filterCond{"project_id = ?", projectID, projectID != ""})
}

func (s *Store) UpsertModelPolicy(ctx context.Context, p ModelPolicy) error {
	role := strings.ToLower(strings.TrimSpace(p.Role))
	if role == "" {
		return fmt.Errorf("policy role is required")
	}
	setDefault(&p.UpdatedAt, time.Now().UTC())
	return s.execErr(ctx, `INSERT INTO model_policies (scope, role, primary_model, fallbacks_json, enabled, updated_at) VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(scope, role) DO UPDATE SET primary_model=excluded.primary_model, fallbacks_json=excluded.fallbacks_json, enabled=excluded.enabled, updated_at=excluded.updated_at`,
		defaultStr(strings.TrimSpace(p.Scope), "global"), role, strings.TrimSpace(p.PrimaryModel), marshalStringSlice(p.Fallbacks), p.Enabled, p.UpdatedAt)
}

func (s *Store) ListModelPolicies(ctx context.Context, scope string) ([]ModelPolicy, error) {
	sc := strings.TrimSpace(scope)
	return queryFiltered(ctx, s, `SELECT scope, role, primary_model, fallbacks_json, enabled, updated_at FROM model_policies`,
		`ORDER BY scope ASC, role ASC`, 0, func(r rowScanner) (ModelPolicy, error) {
			var p ModelPolicy
			var fbJSON string
			if err := r.Scan(&p.Scope, &p.Role, &p.PrimaryModel, &fbJSON, &p.Enabled, &p.UpdatedAt); err != nil {
				return p, err
			}
			unmarshalInto(fbJSON, &p.Fallbacks)
			return p, nil
		}, filterCond{"scope = ?", sc, sc != ""})
}

func (s *Store) DeleteModelPolicy(ctx context.Context, scope, role string) error {
	return s.execErr(ctx, `DELETE FROM model_policies WHERE scope = ? AND role = ?`, strings.TrimSpace(scope), strings.ToLower(strings.TrimSpace(role)))
}

func (s *Store) RecordScoreboardSample(ctx context.Context, sample ScoreboardSample) error {
	role, model := strings.ToLower(strings.TrimSpace(sample.Role)), strings.TrimSpace(sample.Model)
	if role == "" || model == "" {
		return nil
	}
	var passes, speedSamples int64
	if sample.Passed {
		passes = 1
	}
	var tokSec, ttft float64
	if sample.TokPerSec > 0 || sample.TTFTMs > 0 {
		speedSamples, tokSec, ttft = 1, sample.TokPerSec, float64(sample.TTFTMs)
	}
	return s.execErr(ctx, `INSERT INTO scoreboard_stats (role, model, runs, passes, total_steps, speed_samples, sum_tok_per_sec, sum_ttft_ms, compare_wins, actual_spend_usd, list_value_usd, updated_at) VALUES (?, ?, 1, ?, ?, ?, ?, ?, 0, ?, ?, ?) ON CONFLICT(role, model) DO UPDATE SET runs=scoreboard_stats.runs+1, passes=scoreboard_stats.passes+excluded.passes, total_steps=scoreboard_stats.total_steps+excluded.total_steps, speed_samples=scoreboard_stats.speed_samples+excluded.speed_samples, sum_tok_per_sec=scoreboard_stats.sum_tok_per_sec+excluded.sum_tok_per_sec, sum_ttft_ms=scoreboard_stats.sum_ttft_ms+excluded.sum_ttft_ms, actual_spend_usd=scoreboard_stats.actual_spend_usd+excluded.actual_spend_usd, list_value_usd=scoreboard_stats.list_value_usd+excluded.list_value_usd, updated_at=excluded.updated_at`,
		role, model, passes, max(int64(sample.Steps), 0), speedSamples, tokSec, ttft, sample.ActualSpendUSD, sample.ListValueUSD, time.Now().UTC())
}

func (s *Store) RecordCompareWin(ctx context.Context, role, model string) error {
	role, model = defaultStr(strings.ToLower(strings.TrimSpace(role)), "chat"), strings.TrimSpace(model)
	if model == "" {
		return fmt.Errorf("model is required")
	}
	return s.execErr(ctx, `INSERT INTO scoreboard_stats (role, model, runs, passes, total_steps, speed_samples, sum_tok_per_sec, sum_ttft_ms, compare_wins, actual_spend_usd, list_value_usd, updated_at) VALUES (?, ?, 0, 0, 0, 0, 0, 0, 1, 0, 0, ?) ON CONFLICT(role, model) DO UPDATE SET compare_wins=scoreboard_stats.compare_wins+1, updated_at=excluded.updated_at`, role, model, time.Now().UTC())
}

func (s *Store) ListScoreboard(ctx context.Context) ([]ScoreboardRow, error) {
	return queryAll(ctx, s, `SELECT role, model, runs, passes, total_steps, speed_samples, sum_tok_per_sec, sum_ttft_ms, compare_wins, actual_spend_usd, list_value_usd, updated_at FROM scoreboard_stats ORDER BY role ASC, runs DESC, compare_wins DESC, model ASC`,
		func(rs rowScanner) (ScoreboardRow, error) {
			var r ScoreboardRow
			var sumTok, sumTTFT float64
			if err := rs.Scan(&r.Role, &r.Model, &r.Runs, &r.Passes, &r.TotalSteps, &r.SpeedSamples, &sumTok, &sumTTFT, &r.CompareWins, &r.ActualSpendUSD, &r.ListValueUSD, &r.UpdatedAt); err != nil {
				return r, err
			}
			if r.Runs > 0 {
				r.PassRate, r.AvgSteps = (float64(r.Passes)/float64(r.Runs))*100.0, float64(r.TotalSteps)/float64(r.Runs)
			}
			if r.SpeedSamples > 0 {
				r.AvgTokPerSec, r.AvgTTFTMs = sumTok/float64(r.SpeedSamples), sumTTFT/float64(r.SpeedSamples)
			}
			r.SavingsUSD = max(r.ListValueUSD-r.ActualSpendUSD, 0)
			return r, nil
		})
}

func (s *Store) UpsertRunStep(ctx context.Context, st *RunStep) error {
	setDefault(&st.ID, NewID())
	setDefault(&st.StartedAt, time.Now().UTC())
	setDefault(&st.Status, "running")
	tail := func(v string) string { return v[max(len(v)-4000, 0):] }
	thinkTail := func(v string) string { return v[max(len(v)-1500, 0):] }
	detail := st.Detail
	if st.Phase != "tool" {
		detail = tail(detail)
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE runs SET steps=steps WHERE id=? AND status NOT IN ('cancelled', 'timed_out')`), st.RunID); err != nil {
			return err
		}
		if st.Seq > 0 {
			// Durable replay can encounter a step written before IDs were derived from the sequence.
			var id string
			err := tx.QueryRowContext(ctx, s.rebind(`SELECT id FROM run_steps WHERE run_id=? AND seq=? ORDER BY started_at DESC, id LIMIT 1`), st.RunID, st.Seq).Scan(&id)
			if err == nil {
				st.ID = id
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		const q = `INSERT INTO run_steps (id, run_id, project_id, seq, step_name, phase, status, role, model, route_reason, summary, files_json, stdout_tail, stderr_tail, thinking, output_tokens, tokens_per_sec, elapsed_ms, started_at, finished_at, attempt, detail, wait_reason, wait_ms)
			SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
			WHERE NOT EXISTS (SELECT 1 FROM runs WHERE id=? AND status IN ('cancelled', 'timed_out'))
			ON CONFLICT(id) DO UPDATE SET step_name=excluded.step_name, phase=excluded.phase, attempt=excluded.attempt, status=excluded.status, role=excluded.role, model=excluded.model, route_reason=excluded.route_reason, summary=excluded.summary, files_json=excluded.files_json, stdout_tail=excluded.stdout_tail, stderr_tail=excluded.stderr_tail, thinking=excluded.thinking, output_tokens=excluded.output_tokens, tokens_per_sec=excluded.tokens_per_sec, elapsed_ms=excluded.elapsed_ms, finished_at=excluded.finished_at, detail=excluded.detail, wait_reason=excluded.wait_reason, wait_ms=excluded.wait_ms`
		res, err := tx.ExecContext(ctx, s.rebind(q), st.ID, st.RunID, st.ProjectID, st.Seq, st.StepName, st.Phase, st.Status, st.Role, st.Model, st.RouteReason, st.Summary, marshalStringSlice(st.FilesTouched), tail(st.StdoutTail), tail(st.StderrTail), thinkTail(st.Thinking), st.OutputTokens, st.TokensPerSec, st.ElapsedMs, st.StartedAt, st.FinishedAt, st.Attempt, detail, st.WaitReason, st.WaitMs, st.RunID)
		if err := affectedStatus(res, err); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.rebind(`UPDATE runs SET steps=(SELECT COUNT(*) FROM run_steps WHERE run_id=?) WHERE id=?`), st.RunID, st.RunID)
		return err
	})
	if err != nil {
		return err
	}
	s.notify(ctx, PulseRunStep, st.ProjectID, defaultStr(st.RunID, st.ID))
	return nil
}

func (s *Store) ListRunSteps(ctx context.Context, runID string) ([]RunStep, error) {
	return queryAll(ctx, s, `SELECT id, run_id, project_id, seq, step_name, phase, status, role, model, route_reason, summary, files_json, stdout_tail, stderr_tail, thinking, output_tokens, tokens_per_sec, elapsed_ms, started_at, finished_at, attempt, detail, wait_reason, wait_ms FROM run_steps WHERE run_id = ? ORDER BY seq ASC, started_at ASC`,
		func(r rowScanner) (RunStep, error) {
			var st RunStep
			var filesJSON string
			if err := r.Scan(&st.ID, &st.RunID, &st.ProjectID, &st.Seq, &st.StepName, &st.Phase, &st.Status, &st.Role, &st.Model, &st.RouteReason, &st.Summary, &filesJSON, &st.StdoutTail, &st.StderrTail, &st.Thinking, &st.OutputTokens, &st.TokensPerSec, &st.ElapsedMs, &st.StartedAt, &st.FinishedAt, &st.Attempt, &st.Detail, &st.WaitReason, &st.WaitMs); err != nil {
				return st, err
			}
			unmarshalInto(filesJSON, &st.FilesTouched)
			return st, nil
		}, runID)
}

func (s *Store) AddRunSteer(ctx context.Context, runID, message string) (*RunSteer, error) {
	runID, message = strings.TrimSpace(runID), strings.TrimSpace(message)
	if runID == "" || message == "" {
		return nil, fmt.Errorf("run_id and message are required")
	}
	st := &RunSteer{ID: NewID(), RunID: runID, Message: message, CreatedAt: time.Now().UTC()}
	if err := s.execErr(ctx, `INSERT INTO run_steers (id, run_id, message, created_at) VALUES (?, ?, ?, ?)`, st.ID, st.RunID, st.Message, st.CreatedAt); err != nil {
		return st, err
	}
	s.notify(ctx, PulseRunStep, "", st.RunID)
	return st, nil
}

func (s *Store) ListRunSteers(ctx context.Context, runID string) ([]RunSteer, error) {
	return queryAll(ctx, s, `SELECT id, run_id, message, created_at, applied_at, applied_step FROM run_steers WHERE run_id = ? ORDER BY created_at ASC`,
		func(r rowScanner) (RunSteer, error) {
			var st RunSteer
			return st, r.Scan(&st.ID, &st.RunID, &st.Message, &st.CreatedAt, &st.AppliedAt, &st.AppliedStep)
		}, runID)
}

func (s *Store) ConsumePendingRunSteers(ctx context.Context, runID, stepName string) ([]RunSteer, error) {
	pending, err := queryAll(ctx, s, `SELECT id, run_id, message, created_at FROM run_steers WHERE run_id = ? AND applied_at IS NULL ORDER BY created_at ASC`,
		func(r rowScanner) (RunSteer, error) {
			var st RunSteer
			return st, r.Scan(&st.ID, &st.RunID, &st.Message, &st.CreatedAt)
		}, runID)
	if err != nil || len(pending) == 0 {
		return nil, err
	}
	now := time.Now().UTC()
	for i := range pending {
		pending[i].AppliedAt, pending[i].AppliedStep = &now, stepName
		_ = s.execErr(ctx, `UPDATE run_steers SET applied_at = ?, applied_step = ? WHERE id = ?`, now, stepName, pending[i].ID)
	}
	s.notify(ctx, PulseRunStep, "", runID)
	return pending, nil
}

func (s *Store) GetMeta(ctx context.Context, key string) (string, error) {
	var val string
	if err := s.queryRow(ctx, `SELECT value FROM pantheon_meta WHERE key = ?`, key).Scan(&val); err != nil && err != sql.ErrNoRows {
		return "", err
	}
	return val, nil
}

func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	return s.execErr(ctx, `INSERT INTO pantheon_meta (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`, key, value, time.Now().UTC())
}

// InitMeta stores the value only if the key does not exist.
func (s *Store) InitMeta(ctx context.Context, key, value string) error {
	return s.execErr(ctx, `INSERT INTO pantheon_meta (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO NOTHING`, key, value, time.Now().UTC())
}

// ListMetaPrefix returns every metadata entry whose key starts with prefix in key order.
func (s *Store) ListMetaPrefix(ctx context.Context, prefix string) (map[string]string, error) {
	rows, err := s.query(ctx, `SELECT key, value FROM pantheon_meta WHERE key LIKE ? ORDER BY key ASC`, prefix+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		out[key] = value
	}
	return out, rows.Err()
}

func (s *Store) UpsertPushSubscription(ctx context.Context, sub *PushSubscriptionRecord) error {
	if sub == nil || strings.TrimSpace(sub.Endpoint) == "" || strings.TrimSpace(sub.P256DH) == "" || strings.TrimSpace(sub.Auth) == "" {
		return fmt.Errorf("endpoint, p256dh, and auth are required")
	}
	setDefault(&sub.ID, NewID())
	setDefault(&sub.CreatedAt, time.Now().UTC())
	return s.execErr(ctx, `INSERT INTO push_subscriptions (id, endpoint, p256dh, auth, user_agent, created_at) VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(endpoint) DO UPDATE SET p256dh=excluded.p256dh, auth=excluded.auth, user_agent=excluded.user_agent`,
		sub.ID, strings.TrimSpace(sub.Endpoint), strings.TrimSpace(sub.P256DH), strings.TrimSpace(sub.Auth), strings.TrimSpace(sub.UserAgent), sub.CreatedAt)
}

func (s *Store) ListPushSubscriptionRecords(ctx context.Context) ([]PushSubscriptionRecord, error) {
	return queryAll(ctx, s, `SELECT id, endpoint, p256dh, auth, user_agent, created_at FROM push_subscriptions ORDER BY created_at DESC`,
		func(r rowScanner) (PushSubscriptionRecord, error) {
			var rec PushSubscriptionRecord
			return rec, r.Scan(&rec.ID, &rec.Endpoint, &rec.P256DH, &rec.Auth, &rec.UserAgent, &rec.CreatedAt)
		})
}

func (s *Store) DeletePushSubscription(ctx context.Context, endpoint string) error {
	return s.execErr(ctx, `DELETE FROM push_subscriptions WHERE endpoint = ?`, strings.TrimSpace(endpoint))
}

// --- Multi-Repo, Project Split & Project Deletion ---

func repoNameFromURL(u string) string {
	parts := strings.Split(strings.TrimSuffix(strings.TrimRight(u, "/"), ".git"), "/")
	return parts[len(parts)-1]
}

// UpdateProjectMCPRoutes sets the Space MCP route allowlist and records that it is configured.
func (s *Store) UpdateProjectMCPRoutes(ctx context.Context, projectID string, routes []string) (*Project, error) {
	p, err := s.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	p.Manifest.AllowedMCPRoutes = CleanMCPRoutes(routes)
	p.Manifest.MCPRoutesConfigured = true
	if err := s.UpsertProject(ctx, p); err != nil {
		return nil, err
	}
	return s.GetProject(ctx, projectID)
}

func (s *Store) UpdateProjectRepos(ctx context.Context, projectID string, repos []ProjectRepo) (*Project, error) {
	p, err := s.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	clean := make([]ProjectRepo, 0, len(repos))
	for _, r := range repos {
		if u := strings.TrimSpace(r.URL); u != "" {
			clean = append(clean, ProjectRepo{
				Name: defaultStr(strings.TrimSpace(r.Name), repoNameFromURL(u)), URL: u,
				DefaultBranch: defaultStr(strings.TrimSpace(r.DefaultBranch), "main"), Role: defaultStr(strings.TrimSpace(r.Role), "service"),
			})
		}
	}
	p.Manifest.Repos = clean
	if p.RepoURL == "" && len(clean) > 0 {
		p.RepoURL = clean[0].URL
		setDefault(&p.DefaultBranch, clean[0].DefaultBranch)
	}
	if err := s.UpsertProject(ctx, p); err != nil {
		return nil, err
	}
	return s.GetProject(ctx, projectID)
}

func (s *Store) SplitProject(ctx context.Context, sourceID string, req SplitProjectRequest) (*SplitProjectResult, error) {
	src, err := s.GetProject(ctx, sourceID)
	if err != nil {
		return nil, fmt.Errorf("source project %s not found: %w", sourceID, err)
	}
	newID, newName := strings.TrimSpace(req.NewProjectID), strings.TrimSpace(req.NewName)
	if newID == "" || newName == "" || newID == sourceID {
		return nil, fmt.Errorf("valid distinct new_project_id and new_name are required")
	}
	moveSet := make(map[string]bool, len(req.RepoURLs))
	for _, u := range req.RepoURLs {
		if t := strings.TrimSpace(u); t != "" {
			moveSet[t] = true
		}
	}
	var keptRepos, movedRepos []ProjectRepo
	for _, r := range src.Manifest.Repos {
		if moveSet[r.URL] || moveSet[r.Name] {
			movedRepos = append(movedRepos, r)
		} else {
			keptRepos = append(keptRepos, r)
		}
	}
	for u := range moveSet {
		if !slices.ContainsFunc(movedRepos, func(r ProjectRepo) bool { return r.URL == u || r.Name == u }) && (strings.Contains(u, "://") || strings.Contains(u, "/")) {
			movedRepos = append(movedRepos, ProjectRepo{Name: repoNameFromURL(u), URL: u, DefaultBranch: "main", Role: "primary"})
		}
	}

	now, newRepoURL, newBranch := time.Now().UTC(), "", "main"
	if len(movedRepos) > 0 {
		newRepoURL, newBranch = movedRepos[0].URL, defaultStr(movedRepos[0].DefaultBranch, "main")
	}
	src.Manifest.Repos = keptRepos
	if len(keptRepos) > 0 && moveSet[src.RepoURL] {
		src.RepoURL = keptRepos[0].URL
	}
	newManifest := src.Manifest
	newManifest.Repos = movedRepos

	var movedTasks, movedClaims int
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		srcResume := marshalJSON(ProjectResume{CurrentState: fmt.Sprintf("Split %s into dedicated project %s.", newName, newID), NextSuggestedAction: "Continue work on remaining tasks or open /in " + newID + ".", UpdatedAt: now})
		newResume := marshalJSON(ProjectResume{CurrentState: fmt.Sprintf("Split from project %s (%d repo(s), %d task(s), %d claim(s)).", sourceID, len(movedRepos), len(req.TaskIDs), len(req.ClaimIDs)), NextSuggestedAction: "Mount /in " + newID + " in Stream or trigger a focused build.", UpdatedAt: now})
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO projects (`+projectCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, 'auto', '[]', '', '')`), newID, newName, string(src.Stage), newRepoURL, newBranch, marshalJSON(newManifest), newResume, now, now, now); err != nil {
			return fmt.Errorf("create split project %s: %w", newID, err)
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE projects SET repo_url=?, manifest_json=?, resume_json=?, updated_at=?, last_touched_at=? WHERE id=?`), src.RepoURL, marshalJSON(src.Manifest), srcResume, now, now, sourceID); err != nil {
			return fmt.Errorf("update source project %s: %w", sourceID, err)
		}
		move := func(ids []string, q, dst string, old ...any) (int, error) {
			n := 0
			for _, id := range ids {
				if id = strings.TrimSpace(id); id == "" {
					continue
				}
				res, err := tx.ExecContext(ctx, s.rebind(q), append([]any{dst, now, id}, old...)...)
				if err != nil {
					return 0, err
				}
				if c, _ := res.RowsAffected(); c > 0 {
					n++
				}
			}
			return n, nil
		}
		if movedTasks, err = move(req.TaskIDs, `UPDATE tasks SET project_id=?, updated_at=? WHERE id=? AND project_id=?`, newID, sourceID); err != nil {
			return err
		}
		canonical, legacy := claimScopePair(scopeForProject(sourceID))
		movedClaims, err = move(req.ClaimIDs, `UPDATE claims SET scope=?, updated_at=? WHERE id=? AND scope IN (?, ?)`, scopeForProject(newID), canonical, legacy)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.notify(ctx, PulseProjectUpdated, newID, newID)
	updatedSrc, _ := s.GetProject(ctx, sourceID)
	createdNew, _ := s.GetProject(ctx, newID)
	return &SplitProjectResult{SourceProject: updatedSrc, NewProject: createdNew, MovedRepos: len(movedRepos), MovedTasks: movedTasks, MovedClaims: movedClaims}, nil
}

func (s *Store) DeleteProject(ctx context.Context, id string) error {
	if id = strings.TrimSpace(id); id == "" {
		return fmt.Errorf("project id is required")
	}
	scope, legacy := claimScopePair(scopeForProject(id))
	var artifactPaths []string
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		rows, qerr := tx.QueryContext(ctx, s.rebind(`SELECT storage_path FROM artifacts WHERE run_id IN (SELECT id FROM runs WHERE project_id = ?)`), id)
		artifactPaths, _ = scanAll(rows, qerr, scanString)
		for _, q := range []string{
			`DELETE FROM run_steps WHERE run_id IN (SELECT id FROM runs WHERE project_id = ?) OR project_id = ?`,
			`DELETE FROM run_steers WHERE run_id IN (SELECT id FROM runs WHERE project_id = ?)`,
			`DELETE FROM artifacts WHERE run_id IN (SELECT id FROM runs WHERE project_id = ?)`,
			`DELETE FROM evaluations WHERE project_id = ?`,
			`DELETE FROM events WHERE project_id = ?`,
			`DELETE FROM runs WHERE project_id = ?`,
			`DELETE FROM task_edges WHERE task_id IN (SELECT id FROM tasks WHERE project_id = ?) OR depends_on_task_id IN (SELECT id FROM tasks WHERE project_id = ?)`,
			`DELETE FROM tasks WHERE project_id = ?`,
			`DELETE FROM forge_checkpoints WHERE change_id IN (SELECT id FROM forge_changes WHERE space_id = ?)`,
			`DELETE FROM forge_xray_events WHERE change_id IN (SELECT id FROM forge_changes WHERE space_id = ?)`,
			`DELETE FROM forge_changes WHERE space_id = ?`,
			`DELETE FROM space_symbols WHERE space_id = ?`,
			`DELETE FROM trace_spans WHERE space_id = ?`,
		} {
			args := []any{id}
			if strings.Count(q, "?") == 2 {
				args = []any{id, id}
			}
			if _, err := tx.ExecContext(ctx, s.rebind(q), args...); err != nil {
				return fmt.Errorf("delete project children: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM claims WHERE scope IN (?, ?)`), scope, legacy); err != nil {
			return fmt.Errorf("delete project claims: %w", err)
		}
		for _, q := range []string{
			`DELETE FROM model_policies WHERE scope = ?`,
			`DELETE FROM compiled_contexts WHERE scope = ? OR scope = 'global'`,
		} {
			if _, err := tx.ExecContext(ctx, s.rebind(q), scope); err != nil {
				return fmt.Errorf("delete project children: %w", err)
			}
		}
		res, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM projects WHERE id = ?`), id)
		if err != nil {
			return fmt.Errorf("delete project %s: %w", id, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, p := range artifactPaths {
		if p != "" {
			_ = os.Remove(p)
		}
	}
	s.notify(ctx, PulseProjectUpdated, id, id)
	return nil
}

// --- Forge Changes & Space Symbols ---

const forgeChangeCols = `id, space_id, change_id, commit_id, parent_ids_json, run_id, title, summary, status, has_conflict, behavior_changed, diff_ast, diff_text, additions, deletions, preview_url, screenshot_artifact_id, pre_land_op_id, post_land_op_id, files_json, created_at, updated_at, short_id, brief, retry_of, prev_status, status_reason, status_actor, status_changed_at, gate_json, deleted_files_json, number`

func scanForgeChange(r rowScanner) (ForgeChange, error) {
	return scanForgeChangeWith(r)
}

func scanForgeChangeWith(r rowScanner, extra ...any) (ForgeChange, error) {
	var c ForgeChange
	var parentsJSON, status, filesJSON, gateJSON, deletedFilesJSON string
	var number sql.NullInt64
	if err := r.Scan(append([]any{
		&c.ID, &c.SpaceID, &c.ChangeID, &c.CommitID, &parentsJSON, &c.RunID,
		&c.Title, &c.Summary, &status, &c.HasConflict, &c.BehaviorChanged,
		&c.DiffAST, &c.DiffText, &c.Additions, &c.Deletions,
		&c.PreviewURL, &c.ScreenshotArtifactID, &c.PreLandOpID, &c.PostLandOpID,
		&filesJSON, &c.CreatedAt, &c.UpdatedAt, &c.ShortID, &c.Brief, &c.RetryOf, &c.PrevStatus,
		&c.StatusReason, &c.StatusActor, &c.StatusChangedAt, &gateJSON, &deletedFilesJSON, &number,
	}, extra...)...); err != nil {
		return c, err
	}
	c.Number, c.DisplayID = number.Int64, ForgeDisplayID(number.Int64)
	c.Status = ForgeChangeStatus(status)
	unmarshalInto(parentsJSON, &c.ParentIDs)
	if c.ParentIDs == nil {
		c.ParentIDs = []string{}
	}
	unmarshalInto(filesJSON, &c.Files)
	unmarshalInto(deletedFilesJSON, &c.DeletedFiles)
	if c.Status == ForgeStatusGate {
		c.Gate = unmarshalPtr[ForgeGate](gateJSON)
	}
	return c, nil
}

// UpsertForgeChange inserts or updates a ForgeChange node and emits a forge_updated pulse.
// RetitleForgeChange swaps a change title only while it still equals from. It
// reports whether a row changed. Landed changes keep the title their commit has.
func (s *Store) RetitleForgeChange(ctx context.Context, id, from, to string) (bool, error) {
	to = strings.TrimSpace(to)
	if to == "" || to == from {
		return false, nil
	}
	res, err := s.exec(ctx, `UPDATE forge_changes SET title=?, updated_at=? WHERE id=? AND title=? AND status<>?`,
		to, time.Now().UTC(), id, from, string(ForgeStatusLanded))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) UpsertForgeChange(ctx context.Context, c *ForgeChange) error {
	return s.SaveForgeChange(ctx, c, "")
}

func (s *Store) SaveForgeChange(ctx context.Context, c *ForgeChange, expected ForgeChangeStatus) error {
	now := time.Now().UTC()
	setDefault(&c.ID, NewID())
	setDefault(&c.SpaceID, "global")
	setDefault(&c.ChangeID, strings.ToLower(c.ID[:min(12, len(c.ID))]))
	setDefault(&c.Status, ForgeStatusForging)
	setTerminalStatusMetadata(string(c.Status), "change", &c.StatusReason, &c.StatusActor, &c.StatusChangedAt, now)
	if c.ParentIDs == nil {
		c.ParentIDs = []string{}
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	c.UpdatedAt = now
	filesJSON := "{}"
	if len(c.Files) > 0 {
		filesJSON = marshalJSON(c.Files)
	}
	const q = `INSERT INTO forge_changes (` + forgeChangeCols + `, file_count) SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
		COALESCE((SELECT number FROM forge_changes WHERE id=?), ?), ?
		WHERE NOT EXISTS (SELECT 1 FROM runs WHERE id = ? AND status IN ('cancelled', 'timed_out'))
		ON CONFLICT(id) DO UPDATE SET
			change_id=excluded.change_id,
			commit_id=excluded.commit_id,
			parent_ids_json=excluded.parent_ids_json,
			run_id=excluded.run_id,
			title=excluded.title,
			summary=excluded.summary,
			status=excluded.status,
			has_conflict=excluded.has_conflict,
			behavior_changed=excluded.behavior_changed,
			diff_ast=excluded.diff_ast,
			diff_text=excluded.diff_text,
			additions=excluded.additions,
			deletions=excluded.deletions,
			preview_url=excluded.preview_url,
			screenshot_artifact_id=excluded.screenshot_artifact_id,
			pre_land_op_id=excluded.pre_land_op_id,
			post_land_op_id=excluded.post_land_op_id,
			files_json=excluded.files_json,
			deleted_files_json=excluded.deleted_files_json,
			updated_at=excluded.updated_at,
			brief=CASE WHEN excluded.brief <> '' THEN excluded.brief ELSE forge_changes.brief END,
			prev_status=excluded.prev_status, status_reason=excluded.status_reason,
			status_actor=excluded.status_actor, status_changed_at=excluded.status_changed_at,
			gate_json=CASE WHEN excluded.gate_json <> 'null' THEN excluded.gate_json ELSE forge_changes.gate_json END,
			short_id=CASE WHEN forge_changes.short_id = '' THEN excluded.short_id ELSE forge_changes.short_id END,
			number=COALESCE(forge_changes.number, excluded.number),
			file_count=CASE WHEN excluded.file_count > 0 THEN excluded.file_count ELSE forge_changes.file_count END
		WHERE forge_changes.space_id = excluded.space_id
		AND forge_changes.status NOT IN ('abandoned', 'failed', 'declined')
		AND (forge_changes.status <> 'landed' OR ? = 'landed' OR ? = 'landed')
		AND (? = '' OR forge_changes.status = ?)
		RETURNING short_id, number`
	fileCount := len(c.Files) + len(c.DeletedFiles)
	if fileCount == 0 {
		fileCount = forgeFileCount(c.Files, c.DiffText, c.DiffAST)
	}
	var number int64
	var savedShortID string
	err := s.withForgeShortID(ctx, c.ID, func(shortID string) error {
		return s.inTx(ctx, func(tx *sql.Tx) error {
			last, err := s.lockForgeNumber(ctx, tx, c.SpaceID)
			if err != nil {
				return err
			}
			err = tx.QueryRowContext(ctx, s.rebind(q),
				c.ID, c.SpaceID, c.ChangeID, c.CommitID, marshalJSON(c.ParentIDs), c.RunID,
				c.Title, c.Summary, string(c.Status), c.HasConflict, c.BehaviorChanged,
				c.DiffAST, c.DiffText, c.Additions, c.Deletions,
				c.PreviewURL, c.ScreenshotArtifactID, c.PreLandOpID, c.PostLandOpID,
				filesJSON, c.CreatedAt, c.UpdatedAt, shortID, c.Brief, c.RetryOf, c.PrevStatus,
				c.StatusReason, c.StatusActor, c.StatusChangedAt, marshalJSON(c.Gate), marshalJSON(c.DeletedFiles),
				c.ID, last+1, fileCount, c.RunID, c.Status, expected, expected, expected,
			).Scan(&savedShortID, &number)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrStateChanged
			}
			if err == nil && number > last {
				_, err = tx.ExecContext(ctx, s.rebind(`UPDATE forge_change_numbers SET last_number=? WHERE space_id=?`), number, c.SpaceID)
			}
			return err
		})
	})
	if err != nil {
		return err
	}
	c.ShortID, c.Number, c.DisplayID = savedShortID, number, ForgeDisplayID(number)
	s.notify(ctx, PulseForgeUpdated, c.SpaceID, c.ID)
	s.recordForgeLessonBestEffort(ctx, c)
	return nil
}

func (s *Store) GetForgeChange(ctx context.Context, id string) (*ForgeChange, error) {
	if space, number, ok := ParseForgeNumber(id, ""); ok && space != "" {
		return scanOne(s.queryRow(ctx, `SELECT `+forgeChangeCols+` FROM forge_changes WHERE space_id=? AND number=?`, space, number), scanForgeChange)
	}
	if space, shortID, ok := strings.Cut(id, ":"); ok {
		return scanOne(s.queryRow(ctx, `SELECT `+forgeChangeCols+` FROM forge_changes WHERE space_id=? AND short_id=? AND short_id<>''`, space, shortID), scanForgeChange)
	}
	return scanOne(s.queryRow(ctx, `SELECT `+forgeChangeCols+` FROM forge_changes WHERE id=? OR change_id=? OR (short_id=? AND short_id<>'') ORDER BY CASE WHEN id=? THEN 0 WHEN short_id=? THEN 1 ELSE 2 END LIMIT 1`, id, id, id, id, id), scanForgeChange)
}

func (s *Store) GetForgeChangeByRun(ctx context.Context, runID string) (*ForgeChange, error) {
	return scanOne(s.queryRow(ctx, `SELECT `+forgeChangeCols+` FROM forge_changes WHERE run_id = ? ORDER BY updated_at DESC LIMIT 1`, runID), scanForgeChange)
}

func (s *Store) ListForgeChanges(ctx context.Context, spaceID string, status ForgeChangeStatus, limit int) ([]ForgeChange, error) {
	if limit <= 0 {
		limit = 80
	}
	return queryFiltered(ctx, s, `SELECT `+forgeChangeCols+` FROM forge_changes`, `ORDER BY updated_at DESC`, limit, scanForgeChange,
		filterCond{"space_id = ?", strings.TrimSpace(spaceID), strings.TrimSpace(spaceID) != ""},
		filterCond{"status = ?", string(status), strings.TrimSpace(string(status)) != ""})
}

func (s *Store) DeleteForgeChange(ctx context.Context, id string) error {
	ch, _ := s.GetForgeChange(ctx, id)
	if ch != nil {
		id = ch.ID
	}
	res, err := s.exec(ctx, `DELETE FROM forge_changes WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	spaceID := ""
	if ch != nil {
		spaceID = ch.SpaceID
	}
	s.notify(ctx, PulseForgeUpdated, spaceID, id)
	return nil
}

const spaceSymbolCols = `id, space_id, file_path, symbol_name, kind, signature, line, callers_json, updated_at`

func scanSpaceSymbol(r rowScanner) (SpaceSymbol, error) {
	var sym SpaceSymbol
	var callersJSON string
	if err := r.Scan(&sym.ID, &sym.SpaceID, &sym.FilePath, &sym.SymbolName, &sym.Kind, &sym.Signature, &sym.Line, &callersJSON, &sym.UpdatedAt); err != nil {
		return sym, err
	}
	unmarshalInto(callersJSON, &sym.Callers)
	if sym.Callers == nil {
		sym.Callers = []string{}
	}
	return sym, nil
}

// ReplaceSpaceSymbols atomically refreshes the indexed SCIP/AST symbols for a Space.
func (s *Store) ReplaceSpaceSymbols(ctx context.Context, spaceID string, symbols []SpaceSymbol) error {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		return fmt.Errorf("space_id is required")
	}
	now := time.Now().UTC()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM space_symbols WHERE space_id = ?`), spaceID); err != nil {
			return err
		}
		stmt := s.rebind(`INSERT INTO space_symbols (` + spaceSymbolCols + `) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		for _, sym := range symbols {
			setDefault(&sym.ID, NewID())
			sym.SpaceID = spaceID
			setDefault(&sym.Kind, "symbol")
			if sym.Callers == nil {
				sym.Callers = []string{}
			}
			sym.UpdatedAt = now
			if _, err := tx.ExecContext(ctx, stmt,
				sym.ID, sym.SpaceID, sym.FilePath, sym.SymbolName, sym.Kind, sym.Signature, sym.Line, marshalJSON(sym.Callers), sym.UpdatedAt,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

// SearchSpaceSymbols returns matching indexed symbols for a Space in under 30ms.
func (s *Store) SearchSpaceSymbols(ctx context.Context, spaceID, query string, limit int) ([]SpaceSymbol, error) {
	spaceID = strings.TrimSpace(spaceID)
	query = strings.TrimSpace(query)
	if limit <= 0 {
		limit = 30
	}
	if query == "" {
		return queryFiltered(ctx, s, `SELECT `+spaceSymbolCols+` FROM space_symbols`, `ORDER BY file_path ASC, line ASC`, limit, scanSpaceSymbol,
			filterCond{"space_id = ?", spaceID, spaceID != ""})
	}
	pat := "%" + strings.ToLower(query) + "%"
	return queryAll(ctx, s,
		`SELECT `+spaceSymbolCols+` FROM space_symbols WHERE space_id = ? AND (LOWER(symbol_name) LIKE ? OR LOWER(file_path) LIKE ? OR LOWER(signature) LIKE ?) ORDER BY CASE WHEN LOWER(symbol_name) = ? THEN 0 WHEN LOWER(symbol_name) LIKE ? THEN 1 ELSE 2 END, file_path ASC, line ASC LIMIT ?`,
		scanSpaceSymbol, spaceID, pat, pat, pat, strings.ToLower(query), strings.ToLower(query)+"%", limit)
}

const forgeXRayCols = `id, change_id, run_id, source, kind, bin_name, target, detail, created_at`

func scanForgeXRayEvent(r rowScanner) (ForgeXRayEvent, error) {
	var ev ForgeXRayEvent
	return ev, r.Scan(&ev.ID, &ev.ChangeID, &ev.RunID, &ev.Source, &ev.Kind, &ev.Binary, &ev.Target, &ev.Detail, &ev.CreatedAt)
}

// InsertXRayEvent persists one kernel/worker X-Ray security telemetry event and emits a forge_updated pulse.
func (s *Store) InsertXRayEvent(ctx context.Context, ev *ForgeXRayEvent) error {
	if ev == nil || strings.TrimSpace(ev.ChangeID) == "" {
		return fmt.Errorf("change_id is required")
	}
	setDefault(&ev.ID, NewID())
	setDefault(&ev.Source, "worker")
	setDefault(&ev.Kind, "exec")
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	if err := s.execErr(ctx, `INSERT INTO forge_xray_events (`+forgeXRayCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.ID, ev.ChangeID, ev.RunID, ev.Source, ev.Kind, ev.Binary, ev.Target, ev.Detail, ev.CreatedAt); err != nil {
		return err
	}
	spaceID := ""
	if ch, err := s.GetForgeChange(ctx, ev.ChangeID); err == nil && ch != nil {
		spaceID = ch.SpaceID
	}
	s.notify(ctx, PulseForgeUpdated, spaceID, ev.ChangeID)
	return nil
}

// ListXRayEvents returns ordered X-Ray telemetry events for a Forge Change (by change_id or linked run_id).
func (s *Store) ListXRayEvents(ctx context.Context, changeID, runID string, limit int) ([]ForgeXRayEvent, error) {
	if limit <= 0 {
		limit = 200
	}
	changeID, runID = strings.TrimSpace(changeID), strings.TrimSpace(runID)
	if changeID != "" && runID != "" {
		return queryAll(ctx, s, `SELECT `+forgeXRayCols+xrayObservedEvents+` WHERE change_id = ? OR run_id = ? ORDER BY created_at ASC, id LIMIT ?`, scanForgeXRayEvent, changeID, runID, limit)
	}
	return queryFiltered(ctx, s, `SELECT `+forgeXRayCols+xrayObservedEvents, `ORDER BY created_at ASC, id`, limit, scanForgeXRayEvent,
		filterCond{"change_id = ?", changeID, changeID != ""},
		filterCond{"run_id = ?", runID, runID != ""})
}

// --- Forge Checkpoints ---

const forgeCheckpointCols = `id, change_id, run_id, step_num, kind, blake3_hash, commit_id, state_json, size_bytes, created_at`

func scanForgeCheckpoint(r rowScanner) (ForgeCheckpoint, error) {
	var cp ForgeCheckpoint
	return cp, r.Scan(&cp.ID, &cp.ChangeID, &cp.RunID, &cp.StepNum, &cp.Kind, &cp.Blake3Hash, &cp.CommitID, &cp.StateJSON, &cp.SizeBytes, &cp.CreatedAt)
}

func (s *Store) CreateForgeCheckpoint(ctx context.Context, cp *ForgeCheckpoint) error {
	if cp == nil || strings.TrimSpace(cp.ChangeID) == "" {
		return fmt.Errorf("change_id is required")
	}
	setDefault(&cp.ID, NewID())
	setDefault(&cp.Kind, "workspace")
	setDefault(&cp.StateJSON, "{}")
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	if err := s.execErr(ctx, `INSERT INTO forge_checkpoints (`+forgeCheckpointCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		cp.ID, cp.ChangeID, cp.RunID, cp.StepNum, cp.Kind, cp.Blake3Hash, cp.CommitID, cp.StateJSON, cp.SizeBytes, cp.CreatedAt); err != nil {
		return err
	}
	spaceID := ""
	if ch, err := s.GetForgeChange(ctx, cp.ChangeID); err == nil && ch != nil {
		spaceID = ch.SpaceID
	}
	s.notify(ctx, PulseForgeUpdated, spaceID, cp.ChangeID)
	return nil
}

func (s *Store) ListForgeCheckpoints(ctx context.Context, changeID string, limit int) ([]ForgeCheckpoint, error) {
	if limit <= 0 {
		limit = 50
	}
	return queryFiltered(ctx, s, `SELECT `+forgeCheckpointCols+` FROM forge_checkpoints`, `ORDER BY created_at DESC`, limit, scanForgeCheckpoint,
		filterCond{"change_id = ?", strings.TrimSpace(changeID), strings.TrimSpace(changeID) != ""})
}

func (s *Store) GetLatestForgeCheckpoint(ctx context.Context, changeID string) (*ForgeCheckpoint, error) {
	return scanOne(s.queryRow(ctx, `SELECT `+forgeCheckpointCols+` FROM forge_checkpoints WHERE change_id = ? ORDER BY created_at DESC LIMIT 1`, strings.TrimSpace(changeID)), scanForgeCheckpoint)
}

// --- WebAuthn Passkey Credentials ---

const passkeyCols = `id, user_id, credential_id, public_key_cose, sign_count, name, prf_supported, created_at, last_used_at`

func scanPasskey(r rowScanner) (PasskeyCredential, error) {
	var p PasskeyCredential
	var lastUsed sql.NullTime
	var signCount int64
	if err := r.Scan(&p.ID, &p.UserID, &p.CredentialID, &p.PublicKeyCOSE, &signCount, &p.Name, &p.PRFSupported, &p.CreatedAt, &lastUsed); err != nil {
		return p, err
	}
	if signCount > 0 {
		p.SignCount = uint32(signCount)
	}
	if lastUsed.Valid {
		t := lastUsed.Time
		p.LastUsedAt = &t
	}
	return p, nil
}

func (s *Store) CreatePasskeyCredential(ctx context.Context, p *PasskeyCredential) error {
	if p == nil || strings.TrimSpace(p.CredentialID) == "" || len(p.PublicKeyCOSE) == 0 {
		return fmt.Errorf("credential_id and public_key_cose are required")
	}
	setDefault(&p.ID, NewID())
	setDefault(&p.UserID, "operator")
	setDefault(&p.Name, "Passkey")
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	return s.execErr(ctx, `INSERT INTO passkey_credentials (`+passkeyCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.UserID, p.CredentialID, p.PublicKeyCOSE, int64(p.SignCount), p.Name, p.PRFSupported, p.CreatedAt, p.LastUsedAt)
}

func (s *Store) GetPasskeyCredentialByCredID(ctx context.Context, credID string) (*PasskeyCredential, error) {
	return scanOne(s.queryRow(ctx, `SELECT `+passkeyCols+` FROM passkey_credentials WHERE credential_id = ? LIMIT 1`, strings.TrimSpace(credID)), scanPasskey)
}

func (s *Store) ListPasskeyCredentials(ctx context.Context, userID string) ([]PasskeyCredential, error) {
	return queryFiltered(ctx, s, `SELECT `+passkeyCols+` FROM passkey_credentials`, `ORDER BY created_at DESC`, 50, scanPasskey,
		filterCond{"user_id = ?", strings.TrimSpace(userID), strings.TrimSpace(userID) != ""})
}

// ResolveTasksForForgeChange closes linked decision tasks as a group.
func (s *Store) ResolveTasksForForgeChange(ctx context.Context, spaceID, runID, resolution string) (int, error) {
	var resolved int
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		resolved, err = s.resolveTasksForForgeChange(ctx, tx, spaceID, runID, "", resolution, time.Now().UTC())
		return err
	})
	if err != nil {
		return 0, err
	}
	if resolved > 0 {
		s.notify(ctx, PulseInboxUpdated, spaceID, "")
	}
	return resolved, nil
}

func (s *Store) resolveTasksForForgeChange(ctx context.Context, tx *sql.Tx, spaceID, runID, directTaskID, resolution string, now time.Time) (int, error) {
	if runID == "" && directTaskID == "" {
		return 0, nil
	}
	gateTaskIDs := make(map[string]bool)
	if directTaskID != "" {
		gateTaskIDs[directTaskID] = true
	}
	if runID != "" {
		rows, err := tx.QueryContext(ctx, s.rebind(`SELECT gate_json FROM forge_changes WHERE run_id=?`), runID)
		if err != nil {
			return 0, err
		}
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				rows.Close()
				return 0, err
			}
			if gate := unmarshalPtr[ForgeGate](raw); gate != nil && gate.TaskID != "" {
				gateTaskIDs[gate.TaskID] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return 0, err
		}
		rows.Close()
	}
	rows, err := tx.QueryContext(ctx, s.rebind(`SELECT `+taskCols+` FROM tasks WHERE status IN ('waiting_human','blocked') AND (project_id=? OR ?='')`), spaceID, spaceID)
	if err != nil {
		return 0, err
	}
	var tasks []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		if gateTaskIDs[t.ID] || runID != "" && (t.ClaimedByRunID == runID || t.Card != nil && t.Card.RunID == runID) {
			tasks = append(tasks, t)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	for _, t := range tasks {
		if t.Card != nil && t.Card.ChosenOption == "" {
			t.Card.ChosenOption = resolution
		}
		if err := execTaskState(ctx, tx, s, t.ID, TaskStatusDone, t.Card, now); err != nil {
			return 0, err
		}
	}
	return len(tasks), nil
}

// --- Distributed Trace Spans ---

const traceSpanCols = `id, trace_id, span_id, parent_span_id, run_id, space_id, op, service, status, started_at, duration_ms, attrs_json`

func scanTraceSpan(r rowScanner) (TraceSpan, error) {
	var sp TraceSpan
	var attrsJSON string
	if err := r.Scan(&sp.ID, &sp.TraceID, &sp.SpanID, &sp.ParentSpanID, &sp.RunID, &sp.SpaceID, &sp.Op, &sp.Service, &sp.Status, &sp.StartedAt, &sp.DurationMs, &attrsJSON); err != nil {
		return sp, err
	}
	if strings.TrimSpace(attrsJSON) != "" && attrsJSON != "{}" {
		_ = json.Unmarshal([]byte(attrsJSON), &sp.Attrs)
	}
	return sp, nil
}

func (s *Store) InsertTraceSpan(ctx context.Context, sp *TraceSpan) error {
	if sp == nil || strings.TrimSpace(sp.TraceID) == "" || strings.TrimSpace(sp.Op) == "" {
		return nil
	}
	setDefault(&sp.ID, NewID())
	setDefault(&sp.Service, "pantheond")
	setDefault(&sp.Status, "ok")
	if sp.StartedAt.IsZero() {
		sp.StartedAt = time.Now().UTC()
	}
	attrsJSON := "{}"
	if len(sp.Attrs) > 0 {
		if b, err := json.Marshal(sp.Attrs); err == nil {
			attrsJSON = string(b)
		}
	}
	return s.execErr(ctx, `INSERT INTO trace_spans (`+traceSpanCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sp.ID, sp.TraceID, sp.SpanID, sp.ParentSpanID, sp.RunID, sp.SpaceID, sp.Op, sp.Service, sp.Status, sp.StartedAt, sp.DurationMs, attrsJSON)
}

func (s *Store) ListTraceSpansByTraceID(ctx context.Context, traceID string, limit int) ([]TraceSpan, error) {
	if limit <= 0 {
		limit = 200
	}
	return queryFiltered(ctx, s, `SELECT `+traceSpanCols+` FROM trace_spans`, `ORDER BY started_at ASC`, limit, scanTraceSpan,
		filterCond{"trace_id = ?", strings.TrimSpace(traceID), true})
}

func (s *Store) ListTraceSpansByRunID(ctx context.Context, runID string, limit int) ([]TraceSpan, error) {
	if limit <= 0 {
		limit = 200
	}
	return queryFiltered(ctx, s, `SELECT `+traceSpanCols+` FROM trace_spans`, `ORDER BY started_at ASC`, limit, scanTraceSpan,
		filterCond{"run_id = ?", strings.TrimSpace(runID), true})
}

func (s *Store) PruneTraceSpans(ctx context.Context, maxAge time.Duration, maxRows int) error {
	if maxAge <= 0 {
		maxAge = 7 * 24 * time.Hour
	}
	if maxRows <= 0 {
		maxRows = 10000
	}
	cutoff := time.Now().UTC().Add(-maxAge)
	if err := s.execErr(ctx, `DELETE FROM trace_spans WHERE started_at < ?`, cutoff); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM trace_spans WHERE id NOT IN (SELECT id FROM trace_spans ORDER BY started_at DESC LIMIT ?)`), maxRows)
	return err
}

func (s *Store) UpdatePasskeyUsage(ctx context.Context, id string, signCount uint32) error {
	return s.execErr(ctx, `UPDATE passkey_credentials SET sign_count = ?, last_used_at = ? WHERE id = ?`, int64(signCount), time.Now().UTC(), strings.TrimSpace(id))
}

func (s *Store) DeletePasskeyCredential(ctx context.Context, id string) error {
	res, err := s.exec(ctx, `DELETE FROM passkey_credentials WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}
