package controllerstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenRejectsForeignDatabase(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	database := openRawDatabase(t, filepath.Join(root, databaseFileName))
	if _, err := database.Exec(`CREATE TABLE unrelated (value TEXT)`); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := open(context.Background(), root, deterministicOptions()); !errors.Is(err, ErrWrongDatabase) {
		t.Fatalf("Open() error = %s, want ErrWrongDatabase", describeError(err))
	}
}

func TestOpenRejectsWrongApplicationID(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	database := openRawDatabase(t, filepath.Join(root, databaseFileName))
	if _, err := database.Exec(`PRAGMA application_id=42`); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := open(context.Background(), root, deterministicOptions()); !errors.Is(err, ErrWrongDatabase) {
		t.Fatalf("Open() error = %s, want ErrWrongDatabase", describeError(err))
	}
}

func TestOpenRejectsUnknownNewerSchema(t *testing.T) {
	root, path := createClosedStore(t)
	mutateDatabase(t, path, fmt.Sprintf(`PRAGMA user_version=%d`, currentSchema+1))

	if _, err := open(context.Background(), root, deterministicOptions()); !errors.Is(err, ErrUnsupportedSchema) {
		t.Fatalf("Open() error = %s, want ErrUnsupportedSchema", describeError(err))
	}
}

func TestOpenRejectsInconsistentMetadata(t *testing.T) {
	tests := []struct {
		name      string
		statement string
		arguments []any
		want      error
	}{
		{
			name:      "metadata version",
			statement: fmt.Sprintf(`UPDATE controller_metadata SET schema_version=%d WHERE singleton=1`, currentSchema+1),
			want:      ErrUnsupportedSchema,
		},
		{
			name:      "migration checksum",
			statement: `UPDATE controller_schema_migrations SET checksum=? WHERE version=1`,
			arguments: []any{strings.Repeat("0", 64)},
			want:      ErrUnsupportedSchema,
		},
		{
			name:      "missing migration",
			statement: `DELETE FROM controller_schema_migrations WHERE version=1`,
			want:      ErrUnsupportedSchema,
		},
		{
			name:      "creation time mismatch",
			statement: `UPDATE controller_metadata SET created_at='2026-08-26T09:10:12Z' WHERE singleton=1`,
			want:      ErrWrongDatabase,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root, path := createClosedStore(t)
			mutateDatabase(t, path, test.statement, test.arguments...)
			if _, err := open(context.Background(), root, deterministicOptions()); !errors.Is(err, test.want) {
				t.Fatalf("Open() error = %s, want %v", describeError(err), test.want)
			}
		})
	}
}

func TestOpenRejectsMalformedDatabase(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, databaseFileName)
	if err := os.WriteFile(path, []byte("not a sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := open(context.Background(), root, deterministicOptions()); err == nil {
		t.Fatal("Open() accepted malformed database")
	}
}

func TestVerifyDetectsIdentityMutation(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck

	if _, err := store.database.Exec(`PRAGMA application_id=42`); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(context.Background()); !errors.Is(err, ErrWrongDatabase) {
		t.Fatalf("Verify() error = %s, want ErrWrongDatabase", describeError(err))
	}
}

func TestMigrationChecksumIsStable(t *testing.T) {
	for _, test := range []struct {
		name      string
		statement string
		want      string
	}{
		{
			name:      migrationV1Name,
			statement: migrationV1,
			want:      "09519bc7e6fc5831ac13f33e2006f4d42f7e776dc6a295701db86b16f90d1f66",
		},
		{
			name:      migrationV2Name,
			statement: migrationV2,
			want:      "c9fd327dcb49db87d11d1382f33ea11370691f512eb280b16d447b2fb5cb4b02",
		},
		{
			name:      migrationV3Name,
			statement: migrationV3,
			want:      "ac785b1e44fd6f3b164a8ad5b08fad4a9af8298c5cf23fee24ae4034cdd4b239",
		},
		{
			name:      migrationV4Name,
			statement: migrationV4,
			want:      "9e7c99996d6623052e957ca9ab15ad1ac64f6b6a3d03f554abb43aeb7386aa07",
		},
		{
			name:      migrationV5Name,
			statement: migrationV5,
			want:      "8668785262dbcce2b413fbf9b3e2fdcfe53a542136db00972a10447053e73442",
		},
		{
			name:      migrationV6Name,
			statement: migrationV6,
			want:      "d435ddb5c95ac8dee67c939badb546b179c84f042d7fb1a23c5d496f283d69d1",
		},
		{
			name:      migrationV7Name,
			statement: migrationV7,
			want:      "303baf6509ac2de1ae551fa0f0be9c2014d28d67a5c9bd016b880f3cd5b93b94",
		},
		{
			name:      migrationV8Name,
			statement: migrationV8,
			want:      "a2fdbf3cd955696f091c1745657094fca3482b69dfdefa9014ac76da735fe081",
		},
		{
			name:      migrationV9Name,
			statement: migrationV9,
			want:      "4ae5783d16e5fcaf6be6c20115b359ef01200383a0e3031bbd289c40a2477968",
		},
		{
			name:      migrationV10Name,
			statement: migrationV10,
			want:      "cd993191ab76822d326ab91a3532b71840197ae6aeeac04a79b32dccca63e93c",
		},
		{
			name:      migrationV11Name,
			statement: migrationV11,
			want:      "c6c472302e85900666330b548e32acec80e87968c3d0baeeb1d3ac3067b058da",
		},
		{
			name:      migrationV12Name,
			statement: migrationV12,
			want:      "68187ccb664eb2a3e57ab94bbc0fc9a5d134ec65c27d769725d8accde2dfc150",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := migrationChecksum(test.statement)
			if len(got) != 64 {
				t.Fatalf("migration checksum length = %d, want 64", len(got))
			}
			if got != test.want {
				t.Fatalf("migration checksum = %q, want %q", got, test.want)
			}
		})
	}
}

func createClosedStore(t *testing.T) (string, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	store, err := open(context.Background(), root, deterministicOptions())
	if err != nil {
		t.Fatal(err)
	}
	path := store.path
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return root, path
}
