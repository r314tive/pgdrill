// Package objectproof verifies versioned S3 transfers against an independently
// retained inventory. The inventory, not a mutable bucket listing, defines the
// view presented to WAL-G.
package objectproof

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/evidence/objectreads"
	"github.com/r314tive/pgdrill/internal/jsonutil"
	"github.com/r314tive/pgdrill/internal/model"
)

const maxDocument = 16 << 20

type Inventory struct {
	SchemaVersion string   `json:"schema_version"`
	Endpoint      string   `json:"endpoint"`
	Bucket        string   `json:"bucket"`
	Prefix        string   `json:"prefix"`
	Objects       []Object `json:"objects"`
}

type Object struct {
	Key       string    `json:"key"`
	VersionID string    `json:"version_id"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	Modified  time.Time `json:"modified"`
}

func digest(b []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(b)) }

func readDocument(file string, dst any) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxDocument+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxDocument {
		return "", fmt.Errorf("object proof document too large")
	}
	if err := jsonutil.DecodeOneStrict(b, dst); err != nil {
		return "", fmt.Errorf("invalid object proof JSON")
	}
	return digest(b), nil
}

var bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

func loadInventory(file string) (Inventory, string, error) {
	// Override size only at the JSON boundary. Missing and null must not
	// default to zero, which is valid for an explicitly empty object.
	var input struct {
		Inventory
		Objects []struct {
			Object
			Size *int64 `json:"size"`
		} `json:"objects"`
	}
	id, err := readDocument(file, &input)
	if err != nil {
		return Inventory{}, "", err
	}
	inv := input.Inventory
	u, err := url.Parse(inv.Endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || inv.Endpoint != u.Scheme+"://"+u.Host ||
		(u.Scheme != "https" && !(u.Scheme == "http" && u.Hostname() == "127.0.0.1")) {
		return Inventory{}, "", fmt.Errorf("object inventory requires a trusted HTTPS origin or IPv4 loopback")
	}
	if inv.SchemaVersion != "pgdrill.object-inventory/v1" || !bucketName.MatchString(inv.Bucket) || strings.Contains(inv.Bucket, "..") || !objectreads.ValidKey(inv.Prefix) || len(input.Objects) == 0 || len(input.Objects) > objectreads.MaxEntries {
		return Inventory{}, "", fmt.Errorf("invalid object inventory header or count")
	}
	inv.Objects = make([]Object, len(input.Objects))
	previous := ""
	for i, entry := range input.Objects {
		if entry.Size == nil {
			return Inventory{}, "", fmt.Errorf("inventory object %d requires size", i)
		}
		o := entry.Object
		o.Size = *entry.Size
		if !objectreads.ValidKey(o.Key) || !strings.HasPrefix(o.Key, inv.Prefix+"/") || o.Key <= previous || o.Modified.IsZero() || o.Size < 0 || o.Size > objectreads.MaxObject ||
			!model.IsSHA256Digest(o.SHA256) || !objectreads.ValidVersion(o.VersionID) {
			return Inventory{}, "", fmt.Errorf("invalid or unordered inventory object %d", i)
		}
		inv.Objects[i] = o
		previous = o.Key
	}
	return inv, id, nil
}
