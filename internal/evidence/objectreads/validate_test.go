package objectreads

import (
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/evidence/catalog"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/recoveryproof"
)

func TestTransferWindows(t *testing.T) {
	at := func(n int64) time.Time { return time.Unix(n, 0).UTC() }
	hash := "sha256:" + strings.Repeat("a", 64)
	const id = "base_000000010000000000000002"
	for _, tc := range []string{
		"tied completions", "concurrent reads", "reversed completion", "reversed phases",
		"ambiguous boundary", "overlap", "attempt", "reorder", "drop repeat",
		"inconsistent repeat", "other backup", "metadata only", "partial WAL",
		"early WAL", "late WAL", "prefetch", "no inventory",
	} {
		t.Run(tc, func(t *testing.T) {
			env := map[string]string{"WALG_S3_PREFIX": "s3://fixture/main"}
			if err := catalog.BindObjectProfile(env, map[string]string{}); err != nil {
				t.Fatal(err)
			}
			command := func(role string, n int64) model.EvidenceRecord {
				return model.EvidenceRecord{Attributes: map[string]string{model.ProofRoleAttribute: role}, Command: &model.CommandEvidence{Env: env, StartedAt: at(n), FinishedAt: at(n + 3), Args: []string{"backup-fetch"}}}
			}
			base := model.ObjectRead{Key: "main/basebackups_005/" + id + "/tar_partitions/part_001.tar.lz4", VersionID: "v1", Size: 1, SHA256: hash, StartedAt: at(6), FinishedAt: at(7)}
			wal := model.ObjectRead{Key: "main/wal_005/000000010000000000000002.lz4", VersionID: "v2", Size: 2, SHA256: hash, StartedAt: at(11), FinishedAt: at(12)}
			r := model.DrillResult{SchemaVersion: model.CurrentReportSchemaVersion, StartedAt: at(1), FinishedAt: at(20),
				Spec: &model.DrillSpec{Source: model.BackupSourceSpec{ObjectInventoryDigest: hash}}, Backup: model.Backup{ProviderID: id},
				Checks: []model.Check{{Name: recoveryproof.CheckName, EvidenceIDs: []string{"obs"}}},
				Evidence: []model.EvidenceRecord{command(model.ProofRoleBackupDiscovery, 1), command(model.ProofRoleRestoreExecution, 5),
					{Attributes: map[string]string{model.ProofRoleAttribute: model.ProofRolePostgresStart}, CollectedAt: at(10)},
					{ID: "obs", Command: &model.CommandEvidence{StartedAt: at(13)}}},
				ObjectReads: []model.ObjectRead{base, base, wal}}
			x := r.ObjectReads
			switch tc {
			case "concurrent reads":
				// The request that started first may be the last one to finish.
				x[1].StartedAt, x[1].FinishedAt = at(5), at(8)
			case "reversed completion":
				x[0].FinishedAt = at(8)
			case "reversed phases":
				x[1], x[2] = x[2], x[1]
			case "ambiguous boundary":
				r.Evidence[0].Command.FinishedAt = at(5)
				x[0].StartedAt, x[0].FinishedAt = at(5), at(5)
			case "inconsistent repeat":
				x[1].VersionID = "other"
			case "other backup":
				r.Backup.ProviderID = "other"
			case "overlap":
				r.Evidence[0].Command.FinishedAt = at(7)
			case "metadata only":
				x[0].Key = "main/metadata.json"
				x[1] = x[0]
			case "partial WAL":
				x[2].Key += ".partial"
			case "early WAL":
				x[2].StartedAt = at(2)
				x[2].FinishedAt = at(3)
			case "late WAL":
				x[2].FinishedAt = at(14)
			case "prefetch":
				env["WALG_PREFETCH_DIR"] = "/other"
			case "no inventory":
				r.Spec = nil
			}
			r.ObjectReadsDigest = ReadDigest(r)
			switch tc {
			case "attempt":
				r.AttemptID = "different"
			case "reorder":
				x[1], x[2] = x[2], x[1]
			case "drop repeat":
				r.ObjectReads = x[1:]
			}
			wantValid := tc == "tied completions" || tc == "concurrent reads"
			if err := Validate(r); (err == nil) != wantValid {
				t.Fatalf("validation: %v", err)
			}
		})
	}
}
