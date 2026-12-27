package executor

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ncruces/go-sqlite3"
	sqlite3driver "github.com/ncruces/go-sqlite3/driver"
	"github.com/r314tive/pgdrill/internal/filelock"
)

const (
	journalFileName = "executor.db"
	lockFileName    = ".executor.lock"
	busyTimeout     = 5 * time.Second
)

// Journal owns one executor-local database and its exclusive process lock.
type Journal struct {
	database   *sql.DB
	lock       *os.File
	root       string
	path       string
	journalID  string
	executorID string
	now        func() time.Time
	random     io.Reader

	mu       sync.RWMutex
	randomMu sync.Mutex
	closed   bool
}

type openOptions struct {
	now      func() time.Time
	random   io.Reader
	existing bool
}

// Open opens or creates a private journal for exactly one executor identity.
func Open(ctx context.Context, root string, config Config) (*Journal, error) {
	return open(ctx, root, config, openOptions{now: time.Now, random: rand.Reader})
}

// OpenExisting requires an initialized journal. It never creates the state
// directory or bootstraps a missing or empty database.
func OpenExisting(ctx context.Context, root string, config Config) (*Journal, error) {
	return open(ctx, root, config, openOptions{now: time.Now, random: rand.Reader, existing: true})
}

func open(
	ctx context.Context,
	root string,
	config Config,
	options openOptions,
) (_ *Journal, returnErr error) {
	if ctx == nil {
		return nil, fmt.Errorf("executor journal context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("executor journal directory is required")
	}
	root = filepath.Clean(root)
	if !filepath.IsAbs(root) || filepath.Dir(root) == root {
		return nil, fmt.Errorf("executor journal directory must be an absolute non-root path: %s", root)
	}
	if !executorIDPattern.MatchString(config.ExecutorID) {
		return nil, fmt.Errorf("executor id %q is invalid", config.ExecutorID)
	}
	if options.now == nil {
		return nil, fmt.Errorf("executor journal clock is required")
	}
	if options.random == nil {
		return nil, fmt.Errorf("executor journal random source is required")
	}
	prepareDirectory := ensurePrivateDirectory
	if options.existing {
		prepareDirectory = requirePrivateDirectory
	}
	if err := prepareDirectory(root); err != nil {
		return nil, fmt.Errorf("create executor journal directory %s: %w", root, err)
	}
	root, err := canonicalDirectory(root)
	if err != nil {
		return nil, fmt.Errorf("resolve executor journal directory %s: %w", root, err)
	}
	if err := requirePrivateDirectory(root); err != nil {
		return nil, fmt.Errorf("validate executor journal directory %s: %w", root, err)
	}

	lock, err := filelock.OpenPrivate(filepath.Join(root, lockFileName), os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, fmt.Errorf("open executor journal lock: %w", err)
	}
	defer func() {
		if returnErr != nil {
			_ = lock.Close()
		}
	}()
	if err := filelock.Lock(ctx, lock, filelock.Exclusive); err != nil {
		return nil, fmt.Errorf("lock executor journal: %w", err)
	}
	defer func() {
		if returnErr != nil {
			_ = filelock.Unlock(lock)
		}
	}()
	if err := rejectPendingRestore(root); err != nil {
		return nil, err
	}

	path := filepath.Join(root, journalFileName)
	flags := os.O_RDWR
	if !options.existing {
		flags |= os.O_CREATE
	}
	file, err := filelock.OpenPrivate(path, flags)
	if err != nil {
		return nil, fmt.Errorf("open executor journal file: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("close executor journal file: %w", err)
	}
	database, err := openDatabase(path)
	if err != nil {
		return nil, fmt.Errorf("open executor journal database: %w", err)
	}
	defer func() {
		if returnErr != nil {
			_ = database.Close()
		}
	}()
	if err := database.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("connect to executor journal: %w", err)
	}
	if _, err := validateDatabaseSettings(ctx, database, false); err != nil {
		return nil, fmt.Errorf("validate executor journal settings: %w", err)
	}
	metadata, err := initializeOrValidateSchema(ctx, database, config, options)
	if err != nil {
		return nil, err
	}
	if err := verifyJournal(ctx, database, metadata); err != nil {
		return nil, fmt.Errorf("verify executor journal: %w", err)
	}
	if err := invalidateStartupState(ctx, database); err != nil {
		return nil, fmt.Errorf("invalidate prior executor startup session: %w", err)
	}
	if err := requirePrivateFile(path); err != nil {
		return nil, fmt.Errorf("validate executor journal file: %w", err)
	}
	return &Journal{
		database: database, lock: lock, root: root, path: path, journalID: metadata.journalID,
		executorID: config.ExecutorID, now: options.now, random: options.random,
	}, nil
}

func openDatabase(path string) (*sql.DB, error) {
	database, err := sqlite3driver.Open(databaseURI(path), func(connection *sqlite3.Conn) error {
		if err := connection.BusyTimeout(busyTimeout); err != nil {
			return err
		}
		return connection.Exec(`
PRAGMA foreign_keys=ON;
PRAGMA trusted_schema=OFF;
PRAGMA journal_mode=DELETE;
PRAGMA synchronous=EXTRA;
PRAGMA query_only=OFF;
`)
	})
	if err != nil {
		return nil, err
	}
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)
	database.SetConnMaxIdleTime(0)
	database.SetConnMaxLifetime(0)
	return database, nil
}

func databaseURI(path string) string {
	uri := &url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	query := uri.Query()
	query.Set("_txlock", "immediate")
	query.Set("mode", "rw")
	uri.RawQuery = query.Encode()
	return uri.String()
}

func requirePrivateFile(path string) error {
	file, err := filelock.OpenPrivate(path, os.O_RDWR)
	if err != nil {
		return err
	}
	return file.Close()
}

type databaseSettings struct {
	journalMode   string
	synchronous   int64
	foreignKeys   int64
	trustedSchema int64
	queryOnly     int64
	busyTimeoutMS int64
}

func validateDatabaseSettings(
	ctx context.Context,
	database *sql.DB,
	readOnly bool,
) (databaseSettings, error) {
	var settings databaseSettings
	checks := []struct {
		query string
		dest  any
	}{
		{query: `PRAGMA journal_mode`, dest: &settings.journalMode},
		{query: `PRAGMA synchronous`, dest: &settings.synchronous},
		{query: `PRAGMA foreign_keys`, dest: &settings.foreignKeys},
		{query: `PRAGMA trusted_schema`, dest: &settings.trustedSchema},
		{query: `PRAGMA query_only`, dest: &settings.queryOnly},
		{query: `PRAGMA busy_timeout`, dest: &settings.busyTimeoutMS},
	}
	for _, check := range checks {
		if err := database.QueryRowContext(ctx, check.query).Scan(check.dest); err != nil {
			return databaseSettings{}, err
		}
	}
	settings.journalMode = strings.ToLower(settings.journalMode)
	if settings.journalMode != "delete" {
		return databaseSettings{}, fmt.Errorf("journal_mode is %q, expected delete", settings.journalMode)
	}
	if !readOnly && settings.synchronous != 3 {
		return databaseSettings{}, fmt.Errorf("synchronous is %d, expected 3", settings.synchronous)
	}
	if settings.foreignKeys != 1 {
		return databaseSettings{}, fmt.Errorf("foreign_keys is %d, expected 1", settings.foreignKeys)
	}
	if settings.trustedSchema != 0 {
		return databaseSettings{}, fmt.Errorf("trusted_schema is %d, expected 0", settings.trustedSchema)
	}
	expectedQueryOnly := int64(0)
	if readOnly {
		expectedQueryOnly = 1
	}
	if settings.queryOnly != expectedQueryOnly {
		return databaseSettings{}, fmt.Errorf(
			"query_only is %d, expected %d",
			settings.queryOnly,
			expectedQueryOnly,
		)
	}
	if settings.busyTimeoutMS != busyTimeout.Milliseconds() {
		return databaseSettings{}, fmt.Errorf(
			"busy_timeout is %dms, expected %dms",
			settings.busyTimeoutMS,
			busyTimeout.Milliseconds(),
		)
	}
	return settings, nil
}

func (j *Journal) withDatabase(operation func(*sql.DB) error) error {
	if j == nil {
		return ErrClosed
	}
	j.mu.RLock()
	defer j.mu.RUnlock()
	if j.closed || j.database == nil {
		return ErrClosed
	}
	return operation(j.database)
}

// Close releases the database and process lock. It is idempotent. Close does
// not prove that supervised workers have stopped; after a supervisor shutdown
// timeout, the owning process must terminate instead of reopening this journal.
func (j *Journal) Close() error {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return nil
	}
	j.closed = true
	databaseErr := j.database.Close()
	unlockErr := filelock.Unlock(j.lock)
	lockErr := j.lock.Close()
	j.database = nil
	j.lock = nil
	return errors.Join(databaseErr, unlockErr, lockErr)
}
