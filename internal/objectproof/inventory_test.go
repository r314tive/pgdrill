package objectproof

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestInventoryContract(t *testing.T) {
	file := filepath.Join(t.TempDir(), "inventory")
	hash := digest([]byte("x"))
	row := `{"key":"main/a","version_id":"v1","size":1,"modified":"2025-01-01T00:00:00Z","sha256":"` + hash + `"}`
	doc := `{"schema_version":"pgdrill.object-inventory/v1","endpoint":"https://storage.invalid","bucket":"fixture","prefix":"main","objects":[` + row + `]}`
	for _, tc := range [][2]string{{"", ""}, {"https", "http"}, {"storage.invalid", "user@storage.invalid"}, {"storage.invalid", "storage.invalid/path"}, {"v1\",\"size", "null\",\"size"}, {"main/a", "main/../a"}, {"main/a", "other/a"}, {hash, "bad"}, {row, row + "," + row}, {row, ""}, {row, strings.Replace(row, "main/a", "main/z", 1) + "," + row}, {`"size":1`, `"size":1,"size":2`}, {`"size":1`, `"size":1,"extra":2`}} {
		data := []byte(strings.Replace(doc, tc[0], tc[1], 1))
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		inv, id, err := loadInventory(file)
		if tc[0] != "" {
			if err == nil {
				t.Errorf("accepted %v", tc)
			}
			continue
		}
		if err != nil || id != digest(data) {
			t.Fatalf("load: %v", err)
		}
		x := model.ObjectRead{Key: "main/a", VersionID: "v1", Size: 1, SHA256: hash}
		r := model.DrillResult{ObjectReads: []model.ObjectRead{x, x}}
		if err := matchInventory(r, inv); err != nil {
			t.Fatal(err)
		}
		r.ObjectReads[1].VersionID = "other"
		if matchInventory(r, inv) == nil {
			t.Fatal("accepted changed version")
		}
	}
}

func TestInventoryRequiresExplicitSize(t *testing.T) {
	// Even an unused object in an otherwise valid inventory needs a size.
	first := `{"key":"main/a","version_id":"v1","size":1,"modified":"2025-01-01T00:00:00Z","sha256":"` + digest([]byte("x")) + `"}`
	for _, tc := range []struct {
		name, field string
		valid       bool
	}{
		{"missing", "", false},
		{"null", `,"size":null`, false},
		{"uppercase", `,"SIZE":0`, false},
		{"negative", `,"size":-1`, false},
		{"string", `,"size":"0"`, false},
		{"zero", `,"size":0`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := `{"key":"main/b","version_id":"v2","modified":"2025-01-01T00:00:00Z","sha256":"` + digest(nil) + `"` + tc.field + `}`
			doc := []byte(`{"schema_version":"pgdrill.object-inventory/v1","endpoint":"https://storage.invalid","bucket":"fixture","prefix":"main","objects":[` + first + "," + last + `]}`)
			file := filepath.Join(t.TempDir(), "inventory")
			if err := os.WriteFile(file, doc, 0600); err != nil {
				t.Fatal(err)
			}
			inv, id, err := loadInventory(file)
			if (err == nil) != tc.valid {
				t.Fatalf("loadInventory: %v", err)
			}
			if tc.valid && (id != digest(doc) || len(inv.Objects) != 2 || inv.Objects[0].Size != 1 || inv.Objects[1].Size != 0) {
				t.Fatal("inventory identity or sizes changed")
			}
		})
	}
}
