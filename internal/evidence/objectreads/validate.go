// Package objectreads validates the same transfer evidence during execution and replay.
package objectreads

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/evidence/catalog"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/recoveryproof"
)

const MaxEntries = 30000
const MaxObject = 1 << 30

func ValidKey(key string) bool {
	return len(key) <= 1024 && keyName.MatchString(key) && path.Clean(key) == key && !strings.HasPrefix(key, "/") && key != "." && key != ".." && !strings.HasPrefix(key, "../")
}

func ValidVersion(version string) bool {
	return len(version) <= 1024 && versionName.MatchString(version) && !strings.EqualFold(version, "null")
}

var (
	keyName     = regexp.MustCompile(`^[a-zA-Z0-9._/-]+$`)
	versionName = regexp.MustCompile(`^[!-~]+$`)

	partName = regexp.MustCompile(`^part_[0-9]+[.]tar([.][A-Za-z0-9]+)?$`)
	walName  = regexp.MustCompile(`^[0-9A-F]{24}([.](lz4|lzma|zst|br|gzip|gz|zstd))?$`)
)

// Fits bounds the compact JSON transfer sequence including escaped version IDs.
func Fits(used *int, x model.ObjectRead) bool {
	data, err := json.Marshal(x)
	*used += len(data) + 1
	return err == nil && *used < 8<<20
}

type window struct{ start, end time.Time }

func (w window) contains(x model.ObjectRead) bool {
	return !w.start.IsZero() && !x.StartedAt.Before(w.start) && !x.FinishedAt.After(w.end)
}

// ReadDigest binds the complete ordered sequence, including repeated GETs,
// to one attempt. Preserve the trusted report digest separately.
func ReadDigest(r model.DrillResult) string {
	data, err := json.Marshal([]any{"pgdrill.object-reads/v1", r.ID, r.AttemptID, r.SpecDigest, len(r.ObjectReads), r.ObjectReads})
	if err != nil {
		return ""
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data))
}

// Validate checks the retained transfers using the same operation windows as
// the live producer. Catalog discovery or wal-verify alone cannot prove fetch.
func Validate(r model.DrillResult) error {
	if r.Spec == nil || r.Spec.Source.ObjectInventoryDigest == "" {
		if len(r.ObjectReads) > 0 || r.ObjectReadsDigest != "" {
			return fmt.Errorf("object reads without inventory")
		}
		return nil
	}
	if r.SchemaVersion != model.CurrentReportSchemaVersion || len(r.ObjectReads) == 0 || len(r.ObjectReads) > MaxEntries {
		return fmt.Errorf("missing or unsupported versioned object evidence")
	}
	var prefix, observation string
	if !model.IsSHA256Digest(r.ObjectReadsDigest) || r.ObjectReadsDigest != ReadDigest(r) {
		return fmt.Errorf("archive object read sequence differs from seal")
	}
	var discovery, verification, fetch, replay window
	for _, c := range r.Checks {
		if c.Name == recoveryproof.CheckName && len(c.EvidenceIDs) == 1 {
			observation = c.EvidenceIDs[0]
		}
	}
	for _, e := range r.Evidence {
		if e.Attributes[model.ProofRoleAttribute] == model.ProofRolePostgresStart {
			replay.start = e.CollectedAt
		}
		c := e.Command
		if c == nil {
			continue
		}
		if e.ID == observation {
			replay.end = c.StartedAt
		}
		switch e.Attributes[model.ProofRoleAttribute] {
		case model.ProofRoleBackupDiscovery:
			prefix = c.Env["WALG_S3_PREFIX"]
			discovery = window{c.StartedAt, c.FinishedAt}
		case model.ProofRoleCatalogValidation:
			verification = window{c.StartedAt, c.FinishedAt}
		case model.ProofRoleRestoreExecution:
			if len(c.Args) == 0 || c.Args[0] != "backup-fetch" {
				continue
			}
			fetch = window{c.StartedAt, c.FinishedAt}
		default:
			continue
		}
		if err := catalog.ValidateObjectProfile(c.Env); err != nil {
			return err
		}
	}
	last := time.Time{}
	phases := []window{discovery, verification, fetch, replay}
	for _, phase := range phases {
		if phase == (window{}) {
			continue
		}
		if phase.start.IsZero() || phase.start.Before(last) || phase.end.Before(phase.start) {
			return fmt.Errorf("unordered archive transfer windows")
		}
		last = phase.end
	}
	_, root, ok := strings.Cut(strings.TrimPrefix(prefix, "s3://"), "/")
	if !ok || !ValidKey(root) {
		return fmt.Errorf("invalid versioned object prefix")
	}
	base := root + "/basebackups_005/" + r.Backup.ProviderID + "/tar_partitions/"
	wal := root + "/wal_005/"
	var hasBase, hasWAL bool
	seen := map[string]int{}
	var bytes int
	for i, x := range r.ObjectReads {
		if !Fits(&bytes, x) || !ValidKey(x.Key) || !strings.HasPrefix(x.Key, root+"/") ||
			!ValidVersion(x.VersionID) || x.Size < 0 || x.Size > MaxObject || !model.IsSHA256Digest(x.SHA256) ||
			x.StartedAt.Before(r.StartedAt) || x.FinishedAt.Before(x.StartedAt) ||
			!r.FinishedAt.IsZero() && x.FinishedAt.After(r.FinishedAt) {
			return fmt.Errorf("invalid versioned archive transfer")
		}
		// The gateway serializes completions. Together with
		// ordered windows and unique attribution this also orders phases.
		if i > 0 && x.FinishedAt.Before(r.ObjectReads[i-1].FinishedAt) {
			return fmt.Errorf("archive object transfers out of completion order")
		}
		var phase window
		for _, w := range phases {
			if !w.contains(x) {
				continue
			}
			if phase != (window{}) {
				return fmt.Errorf("object transfer falls on a shared phase boundary")
			}
			phase = w
		}
		if phase == (window{}) {
			return fmt.Errorf("object transfer outside WAL-G command and recovery windows")
		}
		if first, ok := seen[x.Key]; ok {
			prev := &r.ObjectReads[first]
			if prev.VersionID != x.VersionID || prev.SHA256 != x.SHA256 || prev.Size != x.Size {
				return fmt.Errorf("inconsistent versions for one archive object")
			}
		} else {
			seen[x.Key] = i
		}
		if x.Size > 0 && phase == fetch && strings.HasPrefix(x.Key, base) && partName.MatchString(strings.TrimPrefix(x.Key, base)) {
			hasBase = true
		}
		if x.Size > 0 && phase == replay && strings.HasPrefix(x.Key, wal) && walName.MatchString(strings.TrimPrefix(x.Key, wal)) {
			hasWAL = true
		}
	}
	if !hasBase || !hasWAL {
		return fmt.Errorf("versioned object proof requires a selected backup part during fetch and a WAL segment before recovery observation")
	}
	return nil
}
