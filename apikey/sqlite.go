package apikey

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"kiro-go/logger"

	_ "modernc.org/sqlite"
)

const schemaVersion = 8

const schemaSQL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
  version INTEGER PRIMARY KEY
);

CREATE TABLE IF NOT EXISTS import_state (
  id TEXT PRIMARY KEY,
  done INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS api_keys (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL DEFAULT '',
  secret_digest TEXT NOT NULL UNIQUE,
  key_prefix TEXT NOT NULL DEFAULT '',
  key_last4 TEXT NOT NULL DEFAULT '',
  enabled INTEGER NOT NULL DEFAULT 1,
  migrated INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  last_used_at INTEGER,
  expires_at INTEGER,
  metadata TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE IF NOT EXISTS api_key_quotas (
  key_id TEXT PRIMARY KEY REFERENCES api_keys(id) ON DELETE CASCADE,
  token_limit INTEGER NOT NULL DEFAULT 0,
  credit_limit REAL NOT NULL DEFAULT 0,
  request_limit INTEGER NOT NULL DEFAULT 0,
  reset_policy TEXT NOT NULL DEFAULT 'lifetime',
  period_start INTEGER NOT NULL DEFAULT 0,
  period_end INTEGER,
  enforcement_mode TEXT NOT NULL DEFAULT 'soft'
);

CREATE TABLE IF NOT EXISTS api_key_usage (
  key_id TEXT NOT NULL REFERENCES api_keys(id) ON DELETE CASCADE,
  period TEXT NOT NULL,
  requests_total INTEGER NOT NULL DEFAULT 0,
  requests_success INTEGER NOT NULL DEFAULT 0,
  requests_failed INTEGER NOT NULL DEFAULT 0,
  requests_cancelled INTEGER NOT NULL DEFAULT 0,
  requests_rejected INTEGER NOT NULL DEFAULT 0,
  requests_reserved INTEGER NOT NULL DEFAULT 0,
  input_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  total_tokens INTEGER NOT NULL DEFAULT 0,
  credits REAL NOT NULL DEFAULT 0,
  last_used_at INTEGER,
  credits_reserved REAL NOT NULL DEFAULT 0,
  tokens_reserved INTEGER NOT NULL DEFAULT 0,
  requests_refused INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (key_id, period)
);

CREATE TABLE IF NOT EXISTS request_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  request_id TEXT NOT NULL DEFAULT '',
  key_id TEXT NOT NULL,
  ts INTEGER NOT NULL,
  endpoint TEXT NOT NULL DEFAULT '',
  client_model TEXT NOT NULL DEFAULT '',
  effective_model TEXT NOT NULL DEFAULT '',
  status_code INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL DEFAULT '',
  input_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  total_tokens INTEGER NOT NULL DEFAULT 0,
  credits REAL NOT NULL DEFAULT 0,
  latency_ms INTEGER NOT NULL DEFAULT 0,
  ttfb_ms INTEGER NOT NULL DEFAULT 0,
  ttfb_known INTEGER NOT NULL DEFAULT 0,
  stream INTEGER NOT NULL DEFAULT 0,
  cancelled INTEGER NOT NULL DEFAULT 0,
  error_code TEXT NOT NULL DEFAULT '',
  sanitized_error TEXT NOT NULL DEFAULT '',
  usage_source TEXT NOT NULL DEFAULT '',
  usage_estimated INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens INTEGER,
  cache_write_tokens INTEGER,
  price_version INTEGER,
  cache_write_1h_tokens INTEGER,
  stop_reason TEXT NOT NULL DEFAULT '',
  refusal_category TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_events_key_ts ON request_events(key_id, ts DESC);
CREATE INDEX IF NOT EXISTS idx_events_key_ts_id ON request_events(key_id, ts DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_events_key_status_ts ON request_events(key_id, status, ts DESC);
CREATE INDEX IF NOT EXISTS idx_events_key_model_ts ON request_events(key_id, effective_model, ts DESC);

CREATE TABLE IF NOT EXISTS usage_hourly (
  key_id TEXT NOT NULL,
  hour_utc INTEGER NOT NULL,
  requests INTEGER NOT NULL DEFAULT 0,
  requests_success INTEGER NOT NULL DEFAULT 0,
  requests_failed INTEGER NOT NULL DEFAULT 0,
  requests_cancelled INTEGER NOT NULL DEFAULT 0,
  requests_rejected INTEGER NOT NULL DEFAULT 0,
  input_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  total_tokens INTEGER NOT NULL DEFAULT 0,
  credits REAL NOT NULL DEFAULT 0,
  latency_ms_sum INTEGER NOT NULL DEFAULT 0,
  ttfb_ms_sum INTEGER NOT NULL DEFAULT 0,
  ttfb_count INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  cache_input_tokens INTEGER NOT NULL DEFAULT 0,
  requests_refused INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (key_id, hour_utc)
);

CREATE TABLE IF NOT EXISTS portal_tokens (
  key_id TEXT PRIMARY KEY REFERENCES api_keys(id) ON DELETE CASCADE,
  token_digest TEXT NOT NULL UNIQUE,
  prefix TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  expires_at INTEGER,
  revoked_at INTEGER
);

CREATE TABLE IF NOT EXISTS portal_sessions (
  id_digest TEXT PRIMARY KEY,
  key_id TEXT NOT NULL REFERENCES api_keys(id) ON DELETE CASCADE,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_sessions_expires ON portal_sessions(expires_at);

CREATE TABLE IF NOT EXISTS provider_error_details (
  request_id TEXT NOT NULL,
  attempt INTEGER NOT NULL DEFAULT 0,
  connection_id TEXT NOT NULL DEFAULT '',
  connection_name TEXT NOT NULL DEFAULT '',
  provider_id TEXT NOT NULL DEFAULT '',
  provider_name TEXT NOT NULL DEFAULT '',
  account_id TEXT NOT NULL DEFAULT '',
  endpoint TEXT NOT NULL DEFAULT '',
  client_model TEXT NOT NULL DEFAULT '',
  effective_model TEXT NOT NULL DEFAULT '',
  upstream_status INTEGER NOT NULL DEFAULT 0,
  upstream_code TEXT NOT NULL DEFAULT '',
  upstream_message TEXT NOT NULL DEFAULT '',
  upstream_request_id TEXT NOT NULL DEFAULT '',
  retry_after TEXT NOT NULL DEFAULT '',
  category TEXT NOT NULL DEFAULT '',
  public_code TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT '',
  detail_truncated INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (request_id, attempt, connection_id)
);
CREATE INDEX IF NOT EXISTS idx_provider_errors_created ON provider_error_details(created_at);

CREATE TABLE IF NOT EXISTS price_books (
  version INTEGER PRIMARY KEY AUTOINCREMENT,
  created_at INTEGER NOT NULL,
  author TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS model_groups (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  models TEXT NOT NULL DEFAULT '[]',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_model_groups_name ON model_groups(name COLLATE NOCASE);

-- Admin history of keys. No foreign key: a key's history outlives the key.
CREATE TABLE IF NOT EXISTS api_key_admin_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  key_id TEXT NOT NULL,
  ts INTEGER NOT NULL,
  action TEXT NOT NULL,
  changes TEXT NOT NULL DEFAULT '{}',
  limit_kind TEXT NOT NULL DEFAULT '',
  amount REAL NOT NULL DEFAULT 0,
  reason TEXT NOT NULL DEFAULT '',
  actor TEXT NOT NULL DEFAULT 'admin',
  ip TEXT NOT NULL DEFAULT '',
  op_id TEXT
);
CREATE INDEX IF NOT EXISTS idx_key_admin_events_key ON api_key_admin_events(key_id, id DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_key_admin_events_op ON api_key_admin_events(op_id) WHERE op_id IS NOT NULL;
`

// Service is the API-key domain store. It is safe for concurrent use.
type Service struct {
	db *sql.DB
	// ro is a read-only pool on the same file for long portal analytics
	// reads (see openReadHandle). Nil when it could not be opened; reader()
	// then falls back to db.
	ro           *sql.DB
	pepper       []byte
	now          func() time.Time
	retain       time.Duration
	hourlyRetain time.Duration
	hub          *portalHub
	handoffHook  func(phase string)
	// rawCache holds the admin overview's aggregates of closed raw-event hours.
	rawCache rawHourCache
}

// Open creates (or opens) the SQLite store and applies schema migrations.
func Open(dbPath string, pepper []byte, opts Options) (*Service, error) {
	if len(pepper) == 0 {
		return nil, fmt.Errorf("api key pepper must not be empty")
	}
	if dbPath == "" {
		return nil, fmt.Errorf("api key database path must not be empty")
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0755); err != nil {
		return nil, fmt.Errorf("create api key db dir: %w", err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// One connection carries every write and every read on the request path
	// (auth, admission, settle): SQLite's writer lock plus our reservation
	// transactions stay simple. Long portal analytics reads over raw events
	// run on a separate read-only pool instead (openReadHandle), so a usage
	// page scanning weeks of events never makes this connection, and so
	// every inference request, wait for it.
	db.SetMaxOpenConns(1)
	db.SetConnMaxLifetime(0)

	if _, err := db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("pragma wal: %w", err)
	}
	if _, err := db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("pragma busy_timeout: %w", err)
	}
	if _, err := db.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("pragma foreign_keys: %w", err)
	}
	if _, err := db.Exec(`PRAGMA synchronous=NORMAL`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("pragma synchronous: %w", err)
	}

	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	if err := ensureSchemaVersion(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	// In-flight reservations die with the process.
	if _, err := db.Exec(`UPDATE api_key_usage SET requests_reserved = 0, credits_reserved = 0, tokens_reserved = 0`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("clear reservations: %w", err)
	}

	now := opts.Now
	if now == nil {
		now = time.Now
	}
	retain := opts.Retention
	if retain <= 0 {
		retain = 30 * 24 * time.Hour
	}
	s := &Service{
		db:           db,
		pepper:       append([]byte(nil), pepper...),
		now:          now,
		retain:       retain,
		hourlyRetain: 365 * 24 * time.Hour,
		hub:          newPortalHub(),
	}
	// WAL is on by now, so readers on the second pool never block the main
	// connection's writer, nor wait for it.
	if ro, err := openReadHandle(dbPath); err != nil {
		logger.Warnf("[ApiKey] read-only analytics connection unavailable, portal reads share the main connection: %v", err)
	} else {
		s.ro = ro
	}
	return s, nil
}

// readPoolSize is how many portal analytics reads can run at once.
const readPoolSize = 2

// openReadHandle opens a small read-only pool on the store's file. It is
// opened as a URI with mode=ro and query_only, so it cannot write even by
// mistake, and with its own busy timeout.
func openReadHandle(dbPath string) (*sql.DB, error) {
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, err
	}
	path := filepath.ToSlash(abs)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "query_only(1)")
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(readPoolSize)
	db.SetMaxIdleConns(readPoolSize)
	db.SetConnMaxLifetime(0)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// reader is the handle for long analytics reads over raw events: the
// read-only pool when it opened, else the main connection.
func (s *Service) reader() *sql.DB {
	if s.ro != nil {
		return s.ro
	}
	return s.db
}

func ensureSchemaVersion(db *sql.DB) error {
	var v int
	if err := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&v); err != nil {
		return fmt.Errorf("schema version: %w", err)
	}
	if v < 1 {
		if _, err := db.Exec(`INSERT INTO schema_migrations(version) VALUES (1)`); err != nil {
			return fmt.Errorf("record schema version 1: %w", err)
		}
		v = 1
	}
	if v < 2 {
		if err := migrateV2(db); err != nil {
			return fmt.Errorf("migrate v2: %w", err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version) VALUES (2)`); err != nil {
			return fmt.Errorf("record schema version 2: %w", err)
		}
		v = 2
	}
	if v < 3 {
		if err := migrateV3(db); err != nil {
			return fmt.Errorf("migrate v3: %w", err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version) VALUES (3)`); err != nil {
			return fmt.Errorf("record schema version 3: %w", err)
		}
		v = 3
	}
	if v < 4 {
		if err := migrateV4(db); err != nil {
			return fmt.Errorf("migrate v4: %w", err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version) VALUES (4)`); err != nil {
			return fmt.Errorf("record schema version 4: %w", err)
		}
		v = 4
	}
	if v < 5 {
		if err := migrateV5(db); err != nil {
			return fmt.Errorf("migrate v5: %w", err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version) VALUES (5)`); err != nil {
			return fmt.Errorf("record schema version 5: %w", err)
		}
		v = 5
	}
	if v < 6 {
		if err := migrateV6(db); err != nil {
			return fmt.Errorf("migrate v6: %w", err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version) VALUES (6)`); err != nil {
			return fmt.Errorf("record schema version 6: %w", err)
		}
		v = 6
	}
	if v < 7 {
		if err := migrateV7(db); err != nil {
			return fmt.Errorf("migrate v7: %w", err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version) VALUES (7)`); err != nil {
			return fmt.Errorf("record schema version 7: %w", err)
		}
		v = 7
	}
	if v < 8 {
		if err := migrateV8(db); err != nil {
			return fmt.Errorf("migrate v8: %w", err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version) VALUES (8)`); err != nil {
			return fmt.Errorf("record schema version 8: %w", err)
		}
	}
	return nil
}

// migrateV8 adds the model result next to the transport result: a refused
// counter on the ledger and the hourly rollup, and the provider's stop reason
// and refusal category on each event. Every column is defaulted, so the change
// is schema-only (no table rewrite) and an older binary keeps running on a V8
// file. Rows written before V8 read as "not reported" (empty strings) and keep
// the status they were stored with; history is not reclassified.
func migrateV8(db *sql.DB) error {
	cols := []struct{ table, column, ddl string }{
		{"api_key_usage", "requests_refused", `ALTER TABLE api_key_usage ADD COLUMN requests_refused INTEGER NOT NULL DEFAULT 0`},
		{"usage_hourly", "requests_refused", `ALTER TABLE usage_hourly ADD COLUMN requests_refused INTEGER NOT NULL DEFAULT 0`},
		{"request_events", "stop_reason", `ALTER TABLE request_events ADD COLUMN stop_reason TEXT NOT NULL DEFAULT ''`},
		{"request_events", "refusal_category", `ALTER TABLE request_events ADD COLUMN refusal_category TEXT NOT NULL DEFAULT ''`},
	}
	for _, c := range cols {
		has, err := columnExists(db, c.table, c.column)
		if err != nil {
			return err
		}
		if has {
			continue
		}
		if _, err := db.Exec(c.ddl); err != nil {
			return err
		}
	}
	return nil
}

// migrateV7 adds credit pricing: the versioned price book table (created by
// the base schema), strict-mode reservations on the usage rows, and per-event
// price version and one-hour cache-write figures. Every change is additive and
// nullable or defaulted, so an older binary keeps running on a V7 file.
// price_version NULL means "not priced"; cache_write_1h_tokens NULL means the
// upstream did not report the tier.
func migrateV7(db *sql.DB) error {
	cols := []struct{ table, column, ddl string }{
		{"api_key_usage", "credits_reserved", `ALTER TABLE api_key_usage ADD COLUMN credits_reserved REAL NOT NULL DEFAULT 0`},
		{"api_key_usage", "tokens_reserved", `ALTER TABLE api_key_usage ADD COLUMN tokens_reserved INTEGER NOT NULL DEFAULT 0`},
		{"request_events", "price_version", `ALTER TABLE request_events ADD COLUMN price_version INTEGER`},
		{"request_events", "cache_write_1h_tokens", `ALTER TABLE request_events ADD COLUMN cache_write_1h_tokens INTEGER`},
	}
	for _, c := range cols {
		has, err := columnExists(db, c.table, c.column)
		if err != nil {
			return err
		}
		if has {
			continue
		}
		if _, err := db.Exec(c.ddl); err != nil {
			return err
		}
	}
	return nil
}

// migrateV6 adds prompt-cache figures. Event columns are nullable on purpose:
// NULL is "the upstream did not report it", which older rows all are. Adding a
// column is a schema-only change in SQLite, so it does not rewrite the table.
// An older binary ignores the columns (every INSERT names its columns).
func migrateV6(db *sql.DB) error {
	stmts := []string{
		`ALTER TABLE request_events ADD COLUMN cache_read_tokens INTEGER`,
		`ALTER TABLE request_events ADD COLUMN cache_write_tokens INTEGER`,
		`ALTER TABLE usage_hourly ADD COLUMN cache_read_tokens INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE usage_hourly ADD COLUMN cache_write_tokens INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE usage_hourly ADD COLUMN cache_input_tokens INTEGER NOT NULL DEFAULT 0`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return err
			}
		}
	}
	return nil
}

func migrateV2(db *sql.DB) error {
	stmts := []string{
		`ALTER TABLE request_events ADD COLUMN usage_source TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE request_events ADD COLUMN usage_estimated INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE usage_hourly ADD COLUMN requests_rejected INTEGER NOT NULL DEFAULT 0`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return err
			}
		}
	}
	return nil
}

func migrateV4(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS provider_error_details (
  request_id TEXT NOT NULL,
  attempt INTEGER NOT NULL DEFAULT 0,
  connection_id TEXT NOT NULL DEFAULT '',
  connection_name TEXT NOT NULL DEFAULT '',
  provider_id TEXT NOT NULL DEFAULT '',
  provider_name TEXT NOT NULL DEFAULT '',
  account_id TEXT NOT NULL DEFAULT '',
  endpoint TEXT NOT NULL DEFAULT '',
  client_model TEXT NOT NULL DEFAULT '',
  effective_model TEXT NOT NULL DEFAULT '',
  upstream_status INTEGER NOT NULL DEFAULT 0,
  upstream_code TEXT NOT NULL DEFAULT '',
  upstream_message TEXT NOT NULL DEFAULT '',
  upstream_request_id TEXT NOT NULL DEFAULT '',
  retry_after TEXT NOT NULL DEFAULT '',
  category TEXT NOT NULL DEFAULT '',
  public_code TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT '',
  detail_truncated INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (request_id, attempt, connection_id)
)`,
		`CREATE INDEX IF NOT EXISTS idx_provider_errors_created ON provider_error_details(created_at)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	return nil
}

// migrateV5 adds the connection dimension to provider_error_details.
//
// The column is only half of it: the primary key has to grow too. attempt is the
// index of a ROUTE TARGET, and one target can now try several keys in turn, so
// (request_id, attempt) is no longer unique — the upsert in
// PutProviderErrorDetail would have each rejected key overwrite the previous
// one, leaving exactly one row where the operator needs to see which of the keys
// failed and how. SQLite cannot alter a primary key in place, so the table is
// rebuilt and the existing rows are carried over with an empty connection_id,
// which is what they legitimately are: failures recorded before pools existed.
func migrateV5(db *sql.DB) error {
	if has, err := columnExists(db, "provider_error_details", "connection_id"); err != nil {
		return err
	} else if has {
		return nil
	}
	stmts := []string{
		`CREATE TABLE provider_error_details_v5 (
  request_id TEXT NOT NULL,
  attempt INTEGER NOT NULL DEFAULT 0,
  connection_id TEXT NOT NULL DEFAULT '',
  connection_name TEXT NOT NULL DEFAULT '',
  provider_id TEXT NOT NULL DEFAULT '',
  provider_name TEXT NOT NULL DEFAULT '',
  account_id TEXT NOT NULL DEFAULT '',
  endpoint TEXT NOT NULL DEFAULT '',
  client_model TEXT NOT NULL DEFAULT '',
  effective_model TEXT NOT NULL DEFAULT '',
  upstream_status INTEGER NOT NULL DEFAULT 0,
  upstream_code TEXT NOT NULL DEFAULT '',
  upstream_message TEXT NOT NULL DEFAULT '',
  upstream_request_id TEXT NOT NULL DEFAULT '',
  retry_after TEXT NOT NULL DEFAULT '',
  category TEXT NOT NULL DEFAULT '',
  public_code TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT '',
  detail_truncated INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (request_id, attempt, connection_id)
)`,
		`INSERT INTO provider_error_details_v5(
  request_id,attempt,provider_id,provider_name,account_id,endpoint,client_model,effective_model,
  upstream_status,upstream_code,upstream_message,upstream_request_id,retry_after,category,public_code,
  detail,detail_truncated,created_at)
 SELECT request_id,attempt,provider_id,provider_name,account_id,endpoint,client_model,effective_model,
  upstream_status,upstream_code,upstream_message,upstream_request_id,retry_after,category,public_code,
  detail,detail_truncated,created_at FROM provider_error_details`,
		`DROP TABLE provider_error_details`,
		`ALTER TABLE provider_error_details_v5 RENAME TO provider_error_details`,
		`CREATE INDEX IF NOT EXISTS idx_provider_errors_created ON provider_error_details(created_at)`,
	}
	for _, st := range stmts {
		if _, err := db.Exec(st); err != nil {
			return err
		}
	}
	return nil
}

// columnExists reports whether a table already carries a column, so a migration
// can be skipped on a database created from the current base schema.
func columnExists(db *sql.DB, table, column string) (bool, error) {
	rows, err := db.Query(`SELECT 1 FROM pragma_table_info(?) WHERE name=?`, table, column)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if rows.Next() {
		return true, rows.Err()
	}
	return false, rows.Err()
}

func migrateV3(db *sql.DB) error {
	stmts := []string{
		`ALTER TABLE request_events ADD COLUMN ttfb_known INTEGER NOT NULL DEFAULT 0`,
		`CREATE INDEX IF NOT EXISTS idx_events_key_ts_id ON request_events(key_id, ts DESC, id DESC)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return err
			}
		}
	}
	return nil
}

func (s *Service) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	var roErr error
	if s.ro != nil {
		roErr = s.ro.Close()
	}
	return errors.Join(s.db.Close(), roErr)
}

// HasKeys reports whether the store holds any key. A read error is returned,
// never folded into "no keys": callers fall back to other auth paths on false.
func (s *Service) HasKeys() (bool, error) {
	if s == nil {
		return false, ErrUnavailable
	}
	var n int
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM api_keys)`).Scan(&n); err != nil {
		ObserveSQL(err, false)
		return false, err
	}
	return n > 0, nil
}

func unixPtr(sec int64) *time.Time {
	if sec <= 0 {
		return nil
	}
	t := time.Unix(sec, 0).UTC()
	return &t
}

func unixOrZero(t *time.Time) interface{} {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.Unix()
}

func scanNullInt64(ns sql.NullInt64) *time.Time {
	if !ns.Valid || ns.Int64 <= 0 {
		return nil
	}
	t := time.Unix(ns.Int64, 0).UTC()
	return &t
}
