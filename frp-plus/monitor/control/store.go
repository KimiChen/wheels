package control

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
	_ "modernc.org/sqlite"
)

// Schema is also used by the development initializer to build an empty database.
//
//go:embed schema.sql
var Schema string

const tunnelSchemaMarker = "-- Tunnel history.\n"
const identitySchemaMarker = "-- Database identity;"

type Store struct {
	db              *sql.DB
	cfg             Config
	migrationBackup string
	// write admits one transaction at a time and guards ingestErr. It is a
	// channel rather than a mutex so that a caller still waiting for its turn
	// can give up when its context ends.
	write     chan struct{}
	ingestErr error
	unhealthy atomic.Bool
	// mu guards the sample buffer and closed. It is never held across I/O, so
	// Accept cannot stall a connection handler behind the database.
	mu      sync.Mutex
	samples []sample
	closed  bool
	// wake tells the ingest goroutine that samples are buffered; Close closes it.
	wake      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

func Open(cfg Config) (*Store, error) {
	return openWithMigrationBackup(cfg, backupBeforeMigration)
}

// The backup callback makes failure-before-DDL testable without injecting a
// filesystem or SQLite replacement into ordinary traffic/configuration paths.
func openWithMigrationBackup(cfg Config, backup func(context.Context, *sql.DB, string, int) (string, error)) (*Store, error) {
	if cfg.TunnelRetentionDays < 0 || cfg.TunnelRetentionDays > 365 {
		return nil, ErrInvalid
	}
	if cfg.ReportInterval == 0 {
		cfg.ReportInterval = time.Second
	}
	if cfg.QueueCapacity == 0 {
		cfg.QueueCapacity = 4096
	}
	if cfg.Location == nil {
		cfg.Location = time.Local
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Path == "" || strings.ContainsAny(cfg.Path, "\x00\r\n") || cfg.ReportInterval < time.Second || cfg.ReportInterval > time.Hour || cfg.QueueCapacity < 1 || cfg.QueueCapacity > 65536 {
		return nil, fmt.Errorf("%w: control configuration", ErrInvalid)
	}
	path, err := filepath.Abs(cfg.Path)
	if err != nil {
		return nil, err
	}
	cfg.Path = path
	if err = securePath(path); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: path}
	q := url.Values{}
	for _, v := range []string{"busy_timeout(5000)", "synchronous(FULL)", "foreign_keys(ON)"} {
		q.Add("_pragma", v)
	}
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	fail := func(err error) (*Store, error) { db.Close(); return nil, err }
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var version, application int
	if err = db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fail(err)
	}
	if err = db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&application); err != nil {
		return fail(err)
	}
	var schemaChange, migrationBackup string
	if version == 0 && application == 0 {
		var tables int
		if err = db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table'").Scan(&tables); err != nil {
			return fail(err)
		}
		if tables != 0 {
			return fail(errors.New("control database must be a new empty database"))
		}
		schemaChange = Schema
	} else if application != 1179798836 || (version < 4 || version > 13) {
		return fail(errors.New("unsupported control database"))
	} else if version < 13 {
		if err = checkRetiredState(ctx, db, path, version); err != nil {
			return fail(err)
		}
		schemaChange, err = migrateHostAndFRPS(version)
		if err != nil {
			return fail(err)
		}
		migrationBackup, err = backup(ctx, db, path, version)
		if err != nil {
			return fail(fmt.Errorf("control migration backup failed: %w", err))
		}
	}
	if schemaChange != "" {
		tx, e := db.BeginTx(ctx, nil)
		if e != nil {
			return fail(e)
		}
		if _, e = tx.ExecContext(ctx, schemaChange); e != nil {
			tx.Rollback()
			return fail(e)
		}
		if version != 0 {
			if e = indexHistoricClients(ctx, tx); e != nil {
				tx.Rollback()
				return fail(e)
			}
			var violations int
			if e = tx.QueryRowContext(ctx, "SELECT count(*) FROM pragma_foreign_key_check").Scan(&violations); e != nil || violations != 0 {
				tx.Rollback()
				return fail(errors.New("control migration failed referential integrity check"))
			}
		}
		if e = tx.Commit(); e != nil {
			return fail(e)
		}
	}
	var mode string
	if err = db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
		return fail(err)
	}
	if mode != "wal" {
		return fail(errors.New("control WAL unavailable"))
	}
	s := &Store{db: db, cfg: cfg, migrationBackup: migrationBackup, write: make(chan struct{}, 1), wake: make(chan struct{}, 1), done: make(chan struct{})}
	go s.ingest()
	return s, nil
}

func schemaSection(start, end string) (string, error) {
	_, suffix, found := strings.Cut(Schema, start)
	if !found {
		return "", errors.New("missing control migration schema")
	}
	section, _, found := strings.Cut(suffix, end)
	if !found {
		return "", errors.New("missing control migration boundary")
	}
	return section, nil
}

// MigrationBackupPath identifies the private consistent pre-migration image.
// It is empty for fresh databases and databases already using the current schema.
func (s *Store) MigrationBackupPath() string { return s.migrationBackup }

// VACUUM INTO reads SQLite's consistent view, including committed WAL records;
// copying the main file would silently omit those records. Delete incomplete
// images, and durably finish a private recovery image before running any DDL.
func backupBeforeMigration(ctx context.Context, db *sql.DB, path string, version int) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+fmt.Sprintf(".pre-v13-v%d-", version)+"*.sqlite")
	if err != nil {
		return "", errors.New("cannot create private migration backup")
	}
	backupPath := f.Name()
	complete := false
	defer func() {
		if !complete {
			_ = os.Remove(backupPath)
		}
	}()
	if err = f.Chmod(0600); err != nil {
		f.Close()
		return "", errors.New("cannot secure migration backup")
	}
	if err = f.Close(); err != nil {
		return "", errors.New("cannot close migration backup")
	}
	if _, err = db.ExecContext(ctx, "VACUUM main INTO ?", backupPath); err != nil {
		return "", errors.New("cannot create consistent migration backup")
	}
	st, err := os.Lstat(backupPath)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
		return "", errors.New("invalid migration backup file")
	}
	f, err = os.OpenFile(backupPath, os.O_RDWR, 0)
	if err != nil {
		return "", errors.New("cannot open migration backup")
	}
	err = f.Sync()
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return "", errors.New("cannot sync migration backup")
	}
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return "", errors.New("cannot open migration backup directory")
	}
	err = directory.Sync()
	closeErr = directory.Close()
	if err != nil || closeErr != nil {
		return "", errors.New("cannot sync migration backup directory")
	}
	complete = true
	return backupPath, nil
}

// securePath is the deployment self-check run once per Open: it creates the
// parent directory and refuses a directory or database files that group or
// others can access. The local filesystem belongs to the service account, so
// this catches installation mistakes and is not repeated while running.
func securePath(path string) error {
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	// SQLite would create a missing database with the process umask.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	for _, p := range []string{parent, path, path + "-wal", path + "-shm"} {
		st, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if st.Mode().Perm()&0077 != 0 {
			return errors.New("control directory and files must have private permissions")
		}
	}
	return nil
}

// acquire waits for the write slot. The caller's context can only keep a
// transaction from starting; a closed store and an ended context both refuse.
func (s *Store) acquire(ctx context.Context) error {
	select {
	case s.write <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	// select picks at random when the slot and the context are both ready.
	err := ctx.Err()
	s.mu.Lock()
	if s.closed {
		err = ErrClosed
	}
	s.mu.Unlock()
	if err != nil {
		<-s.write
	}
	return err
}

// transact commits fn's writes or rolls them back, and reports which. It is
// not tied to any caller context: once started, its result is the real one.
func (s *Store) transact(fn func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) call(ctx context.Context, fn func(*sql.Tx) error) error {
	if err := s.acquire(ctx); err != nil {
		return err
	}
	defer func() { <-s.write }()
	return s.classify(s.transact(fn))
}

// classify maps SQLite constraint violations to conflicts and marks real
// storage failures unhealthy.
func (s *Store) classify(err error) error {
	var constraint interface{ Code() int }
	if errors.As(err, &constraint) && (constraint.Code() == 2067 || constraint.Code() == 1555) {
		err = fmt.Errorf("%w: duplicate configuration value", ErrConflict)
	}
	if err != nil && !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrConflict) && !errors.Is(err, ErrNotFound) {
		s.unhealthy.Store(true)
	}
	return err
}

// Accept never blocks a connection handler: it only appends to a bounded
// buffer. A dropped sample is recoverable through the next cumulative counter
// pair, with a gap marked as partial.
func (s *Store) Accept(id string, at time.Time, m shared.Metrics) bool {
	if !validID(id) {
		return false
	}
	v := observation(id, at, m)
	if v == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if len(s.samples) >= s.cfg.QueueCapacity {
		s.unhealthy.Store(true)
		return false
	}
	s.samples = append(s.samples, *v)
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return true
}

// ingest is the background writer woken by Accept.
func (s *Store) ingest() {
	defer close(s.done)
	for range s.wake {
		s.write <- struct{}{}
		s.drain()
		<-s.write
	}
}

// drain writes the buffered samples, at most 256 per transaction; the caller
// holds the write slot. A failed batch is dropped rather than retried: the
// next report is counted from the stored baseline.
func (s *Store) drain() {
	s.mu.Lock()
	pending := s.samples
	s.samples = nil
	s.mu.Unlock()
	for len(pending) > 0 {
		batch := pending[:min(len(pending), 256)]
		pending = pending[len(batch):]
		err := s.writeBatch(batch)
		if err != nil {
			s.ingestErr = err
		}
		s.unhealthy.Store(err != nil)
	}
}

var errIngestPanic = errors.New("control ingest panicked")

// writeBatch commits one batch. It mostly runs in the background writer, where
// a panic would end the whole process, native forwarding included. A panic
// therefore costs this batch and is reported like any other failed write.
func (s *Store) writeBatch(batch []sample) (err error) {
	defer func() {
		if recover() != nil {
			err = errIngestPanic
		}
	}()
	return s.transact(func(tx *sql.Tx) error { return s.applyBatch(tx, batch) })
}

// applyBatch passes samples through observe one by one in arrival order: the
// accounting depends on the interval and delta between a node's consecutive
// reports.
func (s *Store) applyBatch(tx *sql.Tx, batch []sample) error {
	for _, v := range batch {
		n, err := readNode(tx, v.id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if s.observe(n, v) {
			if err = saveNode(tx, n); err != nil {
				return err
			}
		}
	}
	return nil
}

// Healthy reports durable accounting availability. A successful counter batch
// restores health after a transient failure because it reuses the stored baseline.
func (s *Store) Healthy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && !s.unhealthy.Load()
}

// Flush returns once every sample accepted before it has been written or has
// failed. A failed batch is reported once; drain already recorded it in ingest
// health, so retelling it does not degrade a store that has since recovered.
func (s *Store) Flush(ctx context.Context) error {
	if err := s.acquire(ctx); err != nil {
		return err
	}
	defer func() { <-s.write }()
	s.drain()
	err := s.ingestErr
	s.ingestErr = nil
	return err
}

// Close writes the samples already accepted and then closes the database.
func (s *Store) Close() error {
	s.closeOnce.Do(func() {
		// Taking the write slot waits for the transaction in flight.
		s.write <- struct{}{}
		s.mu.Lock()
		s.closed = true
		close(s.wake)
		s.mu.Unlock()
		s.drain()
		s.closeErr = errors.Join(s.ingestErr, s.db.Close())
		<-s.write
		<-s.done
	})
	return s.closeErr
}
