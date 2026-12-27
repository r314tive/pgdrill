package controllerstore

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
	databaseFileName = "controller.db"
	lockFileName     = ".controller.lock"
	busyTimeout      = 5 * time.Second
)

// ErrClosed identifies an operation attempted after the store released its
// database and process lock.
var ErrClosed = errors.New("controller store is closed")

// Store owns one single-process controller metadata database.
type Store struct {
	root     string
	path     string
	database *sql.DB
	lock     *os.File

	mu     sync.RWMutex
	closed bool
}

// Open opens or creates the controller state store in a dedicated private
// directory. The store owns an exclusive process lock until Close returns.
func Open(ctx context.Context, root string) (*Store, error) {
	return open(ctx, root, openOptions{
		now:    time.Now,
		random: rand.Reader,
	})
}

// OpenExisting requires an initialized controller database. It never creates
// the state directory or bootstraps a missing or empty database.
func OpenExisting(ctx context.Context, root string) (*Store, error) {
	return open(ctx, root, openOptions{now: time.Now, random: rand.Reader, existing: true})
}

type openOptions struct {
	now      func() time.Time
	random   io.Reader
	existing bool
}

func open(ctx context.Context, root string, options openOptions) (_ *Store, returnErr error) {
	if ctx == nil {
		return nil, fmt.Errorf("controller store context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := validateRoot(root)
	if err != nil {
		return nil, err
	}
	if options.now == nil {
		return nil, fmt.Errorf("controller store clock is required")
	}
	if options.random == nil {
		return nil, fmt.Errorf("controller store random source is required")
	}

	prepareDirectory := ensurePrivateDirectory
	if options.existing {
		prepareDirectory = requirePrivateDirectory
	}
	if err := prepareDirectory(root); err != nil {
		return nil, fmt.Errorf("create controller store directory %s: %w", root, err)
	}
	root, err = canonicalPath(root)
	if err != nil {
		return nil, fmt.Errorf("resolve controller store directory %s: %w", root, err)
	}
	if err := requirePrivateDirectory(root); err != nil {
		return nil, fmt.Errorf("validate resolved controller store directory %s: %w", root, err)
	}

	lock, err := filelock.OpenPrivate(filepath.Join(root, lockFileName), os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, fmt.Errorf("open controller store lock: %w", err)
	}
	defer func() {
		if returnErr != nil {
			_ = lock.Close()
		}
	}()
	if err := filelock.Lock(ctx, lock, filelock.Exclusive); err != nil {
		return nil, fmt.Errorf("lock controller store: %w", err)
	}
	defer func() {
		if returnErr != nil {
			_ = filelock.Unlock(lock)
		}
	}()
	if err := rejectPendingRestore(root); err != nil {
		return nil, err
	}

	path := filepath.Join(root, databaseFileName)
	flags := os.O_RDWR
	if !options.existing {
		flags |= os.O_CREATE
	}
	file, err := filelock.OpenPrivate(path, flags)
	if err != nil {
		return nil, fmt.Errorf("open controller database file: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("close controller database file: %w", err)
	}

	database, err := openDatabase(path, false)
	if err != nil {
		return nil, fmt.Errorf("open controller database: %w", err)
	}
	defer func() {
		if returnErr != nil {
			_ = database.Close()
		}
	}()

	if err := database.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("connect to controller database: %w", err)
	}
	if _, err := validateConnectionSettings(ctx, database); err != nil {
		return nil, fmt.Errorf("validate controller database settings: %w", err)
	}
	if _, err := initializeOrValidateSchema(ctx, database, options); err != nil {
		return nil, err
	}
	if err := verifyCurrentDatabase(ctx, database); err != nil {
		return nil, fmt.Errorf("validate controller database: %w", err)
	}
	if err := requirePrivateFile(path); err != nil {
		return nil, fmt.Errorf("validate controller database file: %w", err)
	}

	return &Store{
		root:     root,
		path:     path,
		database: database,
		lock:     lock,
	}, nil
}

func validateRoot(root string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", fmt.Errorf("controller store directory is required")
	}
	root = filepath.Clean(root)
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("controller store directory must be absolute: %s", root)
	}
	if filepath.Dir(root) == root {
		return "", fmt.Errorf("filesystem root cannot be used as the controller store directory: %s", root)
	}
	return root, nil
}

func openDatabase(path string, readOnly bool) (*sql.DB, error) {
	dsn := databaseURI(path, readOnly)
	database, err := sqlite3driver.Open(dsn, func(connection *sqlite3.Conn) error {
		if err := connection.BusyTimeout(busyTimeout); err != nil {
			return err
		}
		statements := `
PRAGMA foreign_keys=ON;
PRAGMA trusted_schema=OFF;
`
		if readOnly {
			statements += "PRAGMA query_only=ON;\n"
		} else {
			statements += `
PRAGMA journal_mode=DELETE;
PRAGMA synchronous=EXTRA;
PRAGMA query_only=OFF;
`
		}
		return connection.Exec(statements)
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

func databaseURI(path string, readOnly bool) string {
	uri := &url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	query := uri.Query()
	if readOnly {
		query.Set("mode", "ro")
	} else {
		query.Set("_txlock", "immediate")
		query.Set("mode", "rw")
	}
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

func (s *Store) withDatabase(operation func(*sql.DB) error) error {
	if s == nil {
		return ErrClosed
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.database == nil {
		return ErrClosed
	}
	return operation(s.database)
}

// Close closes the database and releases the process lock. It is idempotent.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true

	databaseErr := s.database.Close()
	unlockErr := filelock.Unlock(s.lock)
	lockErr := s.lock.Close()
	s.database = nil
	s.lock = nil
	return errors.Join(databaseErr, unlockErr, lockErr)
}
