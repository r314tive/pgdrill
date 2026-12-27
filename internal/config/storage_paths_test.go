package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestValidateLocalStorageDirectory(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "restore")
	for _, test := range []struct {
		name    string
		work    string
		storage string
		valid   bool
	}{
		{"missing parent lock", filepath.Join(work, "parent", "restore"), work + ".pgdrill.lock", false},
		{"lock", work, work + ".pgdrill.lock", false},
		{"below lock", work, filepath.Join(work+".pgdrill.lock", "out"), false},
		{"sibling", work, filepath.Join(root, "state"), true},
		{"shared text prefix", work, work + "-reports", true},
		{"nested siblings", filepath.Join(work, "target"), filepath.Join(work, "reports"), true},
		{"equal", work, work, false},
		{"storage inside target", work, filepath.Join(work, "reports"), false},
		{"target inside storage", work, root, false},
		{"missing target", "", work, false},
		{"missing storage", work, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateLocalStorageDirectory(test.work, test.storage)
			if (err == nil) != test.valid {
				t.Fatalf("ValidateLocalStorageDirectory() = %v, want valid=%v", err, test.valid)
			}
		})
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("validation changed filesystem: %v", err)
	}
}

func TestValidateLocalStorageDirectoryRejectsUnresolvedAliases(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires unprivileged symlinks")
	}
	root := t.TempDir()
	broken := filepath.Join(root, "broken")
	if err := os.Symlink(filepath.Join(root, "missing"), broken); err != nil {
		t.Fatal(err)
	}
	ordinary := filepath.Join(root, "ordinary")
	for _, pair := range [][2]string{{ordinary, broken}, {broken, ordinary}} {
		if err := ValidateLocalStorageDirectory(pair[0], pair[1]); err == nil {
			t.Fatal("accepted unresolved directory alias")
		}
	}
}

func TestStorageLayoutPreventsPublicationInsidePrivateStores(t *testing.T) {
	root := t.TempDir()
	h := filepath.Join(root, "history")
	j := filepath.Join(root, "journal")
	if err := ValidateStorageLayout(h, j, "", filepath.Join(root, "history.json")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{h, root, filepath.Join(h, "runs", "r.json"), filepath.Join(h, ".pending-identity", "identity.json"), filepath.Join(j, "a", "r.json")} {
		if err := ValidateStorageLayout(h, j, path); err == nil {
			t.Errorf("accepted overlapping path %q", path)
		}
	}
	if err := os.Mkdir(h, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := ValidateStorageLayout(h, alias+"/../store.json"); err == nil {
		t.Fatal("accepted ambiguous parent traversal")
	}
	if err := os.Symlink(h, alias); err == nil {
		if err := ValidateStorageLayout(h, j, filepath.Join(alias, "result.json")); err == nil {
			t.Fatal("accepted directory alias")
		}
	}
}

func TestStorageLayoutUsesAncestorIdentity(t *testing.T) {
	root := t.TempDir()
	h := filepath.Join(root, "históry")
	alias := filepath.Join(root, "histo\u0301ry")
	if err := ValidateStorageLayout(h, filepath.Join(alias, "runs", "r.json")); err == nil {
		t.Fatal("accepted alternate spelling of a future history directory")
	}
	if err := os.Mkdir(h, 0700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(h)
	if err != nil {
		t.Fatal(err)
	}
	other, err := os.Stat(alias)
	if err != nil || !os.SameFile(info, other) {
		t.Skip("filesystem distinguishes these spellings")
	}
	if err := ValidateStorageLayout(h, filepath.Join(alias, "runs", "r.json")); err == nil {
		t.Fatal("accepted alternate spelling of history directory")
	}
}
