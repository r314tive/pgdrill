package compatibility

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestParseAndReadMatrixFileRejectOversizedInput(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), MaxMatrixBytes+1)
	if _, err := Parse(payload); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("Parse() error = %v, want size bound", err)
	}

	path := filepath.Join(t.TempDir(), "matrix.yaml")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatalf("write oversized matrix: %v", err)
	}
	if _, err := ReadMatrixFile(path); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("ReadMatrixFile() error = %v, want size bound", err)
	}
}

func TestValidateReferenceRejectsOversizedAndSymlinkedFiles(t *testing.T) {
	root := t.TempDir()
	oversized := filepath.Join(root, "oversized.md")
	if err := os.WriteFile(oversized, nil, 0o600); err != nil {
		t.Fatalf("create oversized reference: %v", err)
	}
	if err := os.Truncate(oversized, maxNativeEvidenceFileBytes+1); err != nil {
		t.Fatalf("truncate oversized reference: %v", err)
	}
	if _, err := validateReference(root, "oversized.md#heading"); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("validateReference() error = %v, want size bound", err)
	}

	target := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(target, []byte("# Heading\n"), 0o600); err != nil {
		t.Fatalf("write symlink target: %v", err)
	}
	link := filepath.Join(root, "linked.md")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("create symlink: %v", err)
	}
	if _, err := validateReference(root, "linked.md"); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("validateReference() error = %v, want symlink rejection", err)
	}
}

func TestCommittedMatrix(t *testing.T) {
	root := filepath.Clean(filepath.Join("..", ".."))
	payload, err := os.ReadFile(filepath.Join(root, "compatibility", "matrix.yaml"))
	if err != nil {
		t.Fatalf("read committed matrix: %v", err)
	}
	matrix, err := Parse(payload)
	if err != nil {
		t.Fatalf("parse committed matrix: %v", err)
	}
	if err := matrix.ValidateReferences(root); err != nil {
		t.Fatalf("validate committed matrix references: %v", err)
	}
	if len(matrix.Entries) != 88 {
		t.Fatalf("matrix entry count = %d, want 88", len(matrix.Entries))
	}

	levels := make(map[string]EvidenceLevel, len(matrix.Entries))
	for _, entry := range matrix.Entries {
		levels[entry.ID] = entry.EvidenceLevel
	}
	for _, id := range []string{
		"provider.barman.fixture",
		"provider.pg-probackup.fixture",
		"provider.pgbackrest.fixture",
		"provider.wal-g.fixture",
	} {
		if levels[id] != EvidenceLevelFixture {
			t.Fatalf("%s level = %q, want fixture", id, levels[id])
		}
	}
	if levels["target.cnpg.field"] != EvidenceLevelField {
		t.Fatalf("CNPG field level = %q, want field", levels["target.cnpg.field"])
	}
	if levels["provider.wal-g.field"] != EvidenceLevelField {
		t.Fatalf("WAL-G field level = %q, want field", levels["provider.wal-g.field"])
	}
	if levels["provider.wal-g.field.v0-2-0-rc-2-pitr"] != EvidenceLevelField {
		t.Fatalf(
			"WAL-G PITR field level = %q, want field",
			levels["provider.wal-g.field.v0-2-0-rc-2-pitr"],
		)
	}
	if levels["provider.barman.field"] != EvidenceLevelField {
		t.Fatalf("Barman field level = %q, want field", levels["provider.barman.field"])
	}
	if levels["provider.pg-probackup.field"] != EvidenceLevelField {
		t.Fatalf("pg_probackup field level = %q, want field", levels["provider.pg-probackup.field"])
	}
	if levels["provider.pgbackrest.field"] != EvidenceLevelField {
		t.Fatalf("pgBackRest field level = %q, want field", levels["provider.pgbackrest.field"])
	}
	for _, id := range []string{
		"provider.barman.field.v0-1-0-alpha-10",
		"provider.pg-probackup.field.v0-1-0-alpha-10",
		"provider.pgbackrest.field.v0-1-0-alpha-10",
		"provider.wal-g.field.v0-1-0-alpha-10",
		"target.cnpg.field.v0-1-0-alpha-10",
		"target.cnpg.field.v0-3-0-alpha-6-plugin",
		"provider.barman.field.v0-3-0-alpha-8-pitr",
		"provider.pg-probackup.field.v0-3-0-alpha-8-pitr",
		"provider.pgbackrest.field.v0-3-0-alpha-8-pitr",
		"provider.barman.field.v0-3-0-alpha-10-linux-amd64",
		"provider.barman.field.v0-3-0-alpha-10-linux-amd64-pitr",
		"provider.pg-probackup.field.v0-3-0-alpha-10-linux-amd64",
		"provider.pg-probackup.field.v0-3-0-alpha-10-linux-amd64-pitr",
		"provider.pgbackrest.field.v0-3-0-alpha-10-linux-amd64",
		"provider.pgbackrest.field.v0-3-0-alpha-10-linux-amd64-pitr",
		"provider.wal-g.field.v0-3-0-alpha-10-linux-amd64",
		"provider.wal-g.field.v0-3-0-alpha-10-linux-amd64-pitr",
		"provider.wal-g.field.v0-3-0-alpha-12-linux-arm64-s3",
		"provider.wal-g.field.v0-3-0-alpha-12-linux-arm64-s3-pitr",
		"provider.barman.field.v0-3-0-alpha-14-postgresql-17-linux-arm64",
		"provider.barman.field.v0-3-0-alpha-14-postgresql-17-linux-arm64-pitr",
		"provider.pg-probackup.field.v0-3-0-alpha-14-postgresql-17-linux-arm64",
		"provider.pg-probackup.field.v0-3-0-alpha-14-postgresql-17-linux-arm64-pitr",
		"provider.pgbackrest.field.v0-3-0-alpha-14-postgresql-17-linux-arm64",
		"provider.pgbackrest.field.v0-3-0-alpha-14-postgresql-17-linux-arm64-pitr",
		"provider.wal-g.field.v0-3-0-alpha-14-postgresql-17-linux-arm64",
		"provider.wal-g.field.v0-3-0-alpha-14-postgresql-17-linux-arm64-pitr",
		"provider.barman.field.v0-3-0-alpha-15-barman-3-13-3-postgresql-17-10-linux-arm64",
		"provider.barman.field.v0-3-0-alpha-15-barman-3-13-3-postgresql-17-10-linux-arm64-pitr",
		"provider.barman.field.v0-3-0-alpha-15-barman-3-19-1-postgresql-18-4-linux-arm64",
		"provider.barman.field.v0-3-0-alpha-15-barman-3-19-1-postgresql-18-4-linux-arm64-pitr",
		"provider.pg-probackup.field.v0-3-0-alpha-15-pg-probackup-2-5-15-postgresql-17-10-linux-arm64",
		"provider.pg-probackup.field.v0-3-0-alpha-15-pg-probackup-2-5-15-postgresql-17-10-linux-arm64-pitr",
		"provider.pg-probackup.field.v0-3-0-alpha-15-pg-probackup-2-5-16-postgresql-18-4-linux-arm64",
		"provider.pg-probackup.field.v0-3-0-alpha-15-pg-probackup-2-5-16-postgresql-18-4-linux-arm64-pitr",
		"provider.pgbackrest.field.v0-3-0-alpha-15-pgbackrest-2-55-1-postgresql-17-10-linux-arm64",
		"provider.pgbackrest.field.v0-3-0-alpha-15-pgbackrest-2-55-1-postgresql-17-10-linux-arm64-pitr",
		"provider.pgbackrest.field.v0-3-0-alpha-15-pgbackrest-2-59-0-postgresql-18-4-linux-arm64",
		"provider.pgbackrest.field.v0-3-0-alpha-15-pgbackrest-2-59-0-postgresql-18-4-linux-arm64-pitr",
		"provider.wal-g.field.v0-3-0-alpha-15-wal-g-3-0-7-postgresql-17-10-linux-arm64",
		"provider.wal-g.field.v0-3-0-alpha-15-wal-g-3-0-7-postgresql-17-10-linux-arm64-pitr",
		"provider.wal-g.field.v0-3-0-alpha-15-wal-g-3-0-8-postgresql-14-23-linux-arm64",
		"provider.wal-g.field.v0-3-0-alpha-15-wal-g-3-0-8-postgresql-14-23-linux-arm64-pitr",
		"provider.wal-g.field.v0-3-0-alpha-15-wal-g-3-0-8-postgresql-15-18-linux-arm64",
		"provider.wal-g.field.v0-3-0-alpha-15-wal-g-3-0-8-postgresql-15-18-linux-arm64-pitr",
		"provider.wal-g.field.v0-3-0-alpha-15-wal-g-3-0-8-postgresql-16-14-linux-arm64",
		"provider.wal-g.field.v0-3-0-alpha-15-wal-g-3-0-8-postgresql-16-14-linux-arm64-pitr",
		"provider.wal-g.field.v0-3-0-alpha-15-wal-g-3-0-8-postgresql-18-4-linux-arm64",
		"provider.wal-g.field.v0-3-0-alpha-15-wal-g-3-0-8-postgresql-18-4-linux-arm64-pitr",
		"provider.wal-g.field.v0-3-0-dev-postgresql-18-4-yandex-cloud-linux-amd64",
	} {
		if levels[id] != EvidenceLevelField {
			t.Fatalf("%s level = %q, want field", id, levels[id])
		}
	}

	const nativeAMD64Commit = "b88ac851f47b3e2869c165ac6b418aeabfac9cf4"
	nativeAMD64Entries := 0
	nativeAMD64Points := make(map[string]map[model.RecoveryTargetType]struct{})
	for _, entry := range matrix.Entries {
		if len(entry.PGDrillCommits) != 1 || entry.PGDrillCommits[0] != nativeAMD64Commit {
			continue
		}
		nativeAMD64Entries++
		if entry.EvidenceLevel != EvidenceLevelField || len(entry.Platforms) != 1 || entry.Platforms[0] != "linux/amd64" {
			t.Fatalf("native amd64 entry has invalid boundary: %#v", entry)
		}
		if len(entry.RecoveryTargets) != 1 || len(entry.ImplementationVersions) != 1 || len(entry.PostgreSQLVersions) != 1 {
			t.Fatalf("native amd64 entry is not one exact point: %#v", entry)
		}
		point := strings.Join([]string{
			entry.Implementation,
			entry.ImplementationVersions[0],
			entry.PostgreSQLVersions[0],
		}, "\x00")
		if nativeAMD64Points[point] == nil {
			nativeAMD64Points[point] = make(map[model.RecoveryTargetType]struct{})
		}
		nativeAMD64Points[point][entry.RecoveryTargets[0]] = struct{}{}
	}
	if nativeAMD64Entries != 26 || len(nativeAMD64Points) != 13 {
		t.Fatalf("native amd64 campaign has %d entries across %d points, want 26 across 13", nativeAMD64Entries, len(nativeAMD64Points))
	}
	for point, targets := range nativeAMD64Points {
		for _, target := range []model.RecoveryTargetType{model.RecoveryTargetLatest, model.RecoveryTargetTimestamp} {
			if _, exists := targets[target]; !exists {
				t.Fatalf("native amd64 point %q lacks %s", point, target)
			}
		}
	}

	fixtureProviders := make(map[model.ProviderType]Entry)
	for _, entry := range matrix.Entries {
		if strings.HasSuffix(entry.ID, "-pitr") {
			if len(entry.RecoveryTargets) != 1 || entry.RecoveryTargets[0] != model.RecoveryTargetTimestamp {
				t.Fatalf("%s recovery targets = %#v, want timestamp", entry.ID, entry.RecoveryTargets)
			}
		}
		if entry.Component == ComponentProvider && entry.EvidenceLevel == EvidenceLevelFixture {
			provider := model.ProviderType(entry.Implementation)
			if _, exists := fixtureProviders[provider]; exists {
				t.Fatalf("provider %q has duplicate fixture evidence entries", provider)
			}
			fixtureProviders[provider] = entry
		}
	}
	overview := model.ProjectOverview()
	for _, provider := range overview.Providers {
		entry, exists := fixtureProviders[provider]
		if !exists {
			t.Fatalf("provider %q has no fixture evidence entry", provider)
		}
		for _, target := range overview.RecoveryTargets {
			found := false
			for _, actual := range entry.RecoveryTargets {
				found = found || actual == target
			}
			if !found {
				t.Fatalf("provider %q fixture entry does not cover recovery target %q", provider, target)
			}
		}
	}
}

func TestCommittedMatrixEncodingIsCanonical(t *testing.T) {
	root := filepath.Clean(filepath.Join("..", ".."))
	payload, err := os.ReadFile(filepath.Join(root, "compatibility", "matrix.yaml"))
	if err != nil {
		t.Fatalf("read committed matrix: %v", err)
	}
	matrix, err := Parse(payload)
	if err != nil {
		t.Fatalf("parse committed matrix: %v", err)
	}
	encoded, err := Marshal(matrix)
	if err != nil {
		t.Fatalf("marshal committed matrix: %v", err)
	}
	if string(encoded) != string(payload) {
		t.Fatal("compatibility matrix is not in canonical encoded form")
	}
}

func TestValidateTimestampPITREvidenceRequiresBoundaryAndPolicy(t *testing.T) {
	recoveredAt := time.Date(2026, 7, 28, 2, 4, 35, 0, time.UTC)
	verdicts := make([]model.PolicyVerdict, 0, len(model.RecoveryPolicyAssertions()))
	for _, assertion := range model.RecoveryPolicyAssertions() {
		verdicts = append(verdicts, model.PolicyVerdict{
			Assertion: assertion,
			Required:  true,
			Status:    model.PolicyVerdictPassed,
		})
	}
	result := model.DrillResult{
		RecoveryTarget: model.RecoveryTarget{
			Type:  model.RecoveryTargetTimestamp,
			Value: "2026-07-28T02:04:32.011927Z",
		},
		Checks: []model.Check{{
			Name:        "timestamp_boundary_replayed",
			Probe:       model.ProbeSQL,
			Status:      model.CheckStatusPassed,
			EvidenceIDs: []string{"sql:run:1"},
		}},
		PolicyEvaluation: &model.RecoveryPolicyEvaluation{
			RecoveryProvenAt: &recoveredAt,
			Verdicts:         verdicts,
		},
	}
	if err := validateTimestampPITREvidence(result); err != nil {
		t.Fatalf("valid timestamp PITR evidence rejected: %v", err)
	}

	result.Checks[0].EvidenceIDs = nil
	if err := validateTimestampPITREvidence(result); err == nil || !strings.Contains(err.Error(), "SQL boundary") {
		t.Fatalf("missing-boundary-evidence error = %v", err)
	}
	result.Checks[0].EvidenceIDs = []string{"sql:run:1"}

	result.PolicyEvaluation.Verdicts[1].Status = model.PolicyVerdictFailed
	if err := validateTimestampPITREvidence(result); err == nil || !strings.Contains(err.Error(), "rpo") {
		t.Fatalf("failed-RPO error = %v", err)
	}
}

func TestValidateRuntimeInventoryBindsCrossArchitectureCandidate(t *testing.T) {
	entry := Entry{
		PGDrillVersions: []string{"v0.3.0-alpha.10"},
		PGDrillCommits: []string{
			"2f6b72ac8e94911f1c6b70ec1ecdcd50ca8e35ae",
		},
		Platforms:    []string{"linux/amd64"},
		Capabilities: []string{"cross_architecture_functional"},
	}
	payload := strings.Join([]string{
		"container_image_id=sha256:" + strings.Repeat("1", 64),
		"container_image_architecture=amd64",
		"docker_arch=aarch64",
		"build_target=linux/amd64",
		"go=go version go1.26.5 darwin/arm64",
		"build_source=release_archive",
		"version=v0.3.0-alpha.10",
		"commit=2f6b72ac8e94911f1c6b70ec1ecdcd50ca8e35ae",
		"build_date=2026-07-28T07:38:06+05:00",
		"pgdrill_sha256=" + strings.Repeat("2", 64),
		"release_archive=pgdrill_0.3.0-alpha.10_linux_amd64.tar.gz",
		"release_archive_sha256=" + strings.Repeat("3", 64),
	}, "\n") + "\n"
	path := filepath.Join(t.TempDir(), "runtime.txt")
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatalf("write runtime inventory: %v", err)
	}
	if err := validateRuntimeInventory(entry, path); err != nil {
		t.Fatalf("valid runtime inventory rejected: %v", err)
	}

	sameArchitecture := strings.Replace(payload, "docker_arch=aarch64", "docker_arch=amd64", 1)
	if err := os.WriteFile(path, []byte(sameArchitecture), 0o600); err != nil {
		t.Fatalf("write same-architecture runtime inventory: %v", err)
	}
	if err := validateRuntimeInventory(entry, path); err == nil ||
		!strings.Contains(err.Error(), "does not prove cross-architecture") {
		t.Fatalf("same-architecture error = %v", err)
	}

	wrongArchive := strings.Replace(
		payload,
		"pgdrill_0.3.0-alpha.10_linux_amd64.tar.gz",
		"pgdrill_0.3.0-alpha.10_linux_arm64.tar.gz",
		1,
	)
	if err := os.WriteFile(path, []byte(wrongArchive), 0o600); err != nil {
		t.Fatalf("write wrong-archive runtime inventory: %v", err)
	}
	if err := validateRuntimeInventory(entry, path); err == nil ||
		!strings.Contains(err.Error(), "release_archive") {
		t.Fatalf("wrong-archive error = %v", err)
	}
}

func TestValidateRuntimeInventoryBindsS3CompatibleTopology(t *testing.T) {
	entry := Entry{
		PGDrillVersions: []string{"v0.3.0-alpha.12"},
		PGDrillCommits: []string{
			"9ea9a3b68ee12a457b1cb2195e9b268a7ea9203c",
		},
		Platforms:    []string{"linux/arm64"},
		Capabilities: []string{"s3_compatible_object_storage"},
	}
	payload := strings.Join([]string{
		"container_image_id=sha256:" + strings.Repeat("1", 64),
		"container_image_architecture=arm64",
		"docker_arch=aarch64",
		"build_target=linux/arm64",
		"go=go version go1.26.0 darwin/arm64",
		"build_source=release_archive",
		"version=v0.3.0-alpha.12",
		"commit=9ea9a3b68ee12a457b1cb2195e9b268a7ea9203c",
		"build_date=2026-07-28T08:10:25+05:00",
		"pgdrill_sha256=" + strings.Repeat("2", 64),
		"release_archive=pgdrill_0.3.0-alpha.12_linux_arm64.tar.gz",
		"release_archive_sha256=" + strings.Repeat("3", 64),
		"storage_backend=s3-compatible",
		"storage_endpoint=http://minio:9000",
		"storage_bucket=pgdrill-walg",
		"storage_network=internal",
	}, "\n") + "\n"
	path := filepath.Join(t.TempDir(), "runtime.txt")
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatalf("write runtime inventory: %v", err)
	}
	if err := validateRuntimeInventory(entry, path); err != nil {
		t.Fatalf("valid S3 runtime inventory rejected: %v", err)
	}

	localStorage := strings.Replace(payload, "storage_backend=s3-compatible", "storage_backend=file", 1)
	if err := os.WriteFile(path, []byte(localStorage), 0o600); err != nil {
		t.Fatalf("write filesystem runtime inventory: %v", err)
	}
	if err := validateRuntimeInventory(entry, path); err == nil ||
		!strings.Contains(err.Error(), "storage_backend") {
		t.Fatalf("filesystem-backend error = %v", err)
	}
}

func TestValidateRuntimeInventoryBindsNativeArchitectureAndCNPGPlugin(t *testing.T) {
	commit := strings.Repeat("a", 40)
	digest := strings.Repeat("b", 64)
	entry := Entry{
		Component:              ComponentTarget,
		Implementation:         "cnpg",
		ImplementationVersions: []string{"1.29.2"},
		PGDrillVersions:        []string{"v0.3.0-alpha.19"},
		PGDrillCommits:         []string{commit},
		PostgreSQLVersions:     []string{"15.17"},
		Platforms:              []string{"linux/amd64"},
		Capabilities:           []string{"barman_cloud_plugin_recovery"},
	}
	payload := strings.Join([]string{
		"recovery_mode=plugin",
		"cnpg_version=1.29.2",
		"postgresql_version=15.17",
		"barman_cloud_plugin_version=0.13.0",
		"docker_arch=amd64",
		"build_target=linux/amd64",
		"go=go version go1.26.5 linux/amd64",
		"build_source=release_archive",
		"version=v0.3.0-alpha.19",
		"commit=" + commit,
		"build_date=2026-08-12T00:00:00Z",
		"pgdrill_sha256=" + digest,
		"release_archive=pgdrill_0.3.0-alpha.19_linux_amd64.tar.gz",
		"release_archive_sha256=" + digest,
	}, "\n") + "\n"
	path := filepath.Join(t.TempDir(), "runtime.txt")
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateRuntimeInventory(entry, path); err != nil {
		t.Fatalf("valid CNPG runtime inventory rejected: %v", err)
	}

	wrongArchitecture := strings.Replace(payload, "docker_arch=amd64", "docker_arch=arm64", 1)
	if err := os.WriteFile(path, []byte(wrongArchitecture), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateRuntimeInventory(entry, path); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("wrong native architecture error = %v", err)
	}

	missingPluginVersion := strings.Replace(payload, "barman_cloud_plugin_version=0.13.0\n", "", 1)
	if err := os.WriteFile(path, []byte(missingPluginVersion), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateRuntimeInventory(entry, path); err == nil || !strings.Contains(err.Error(), "barman_cloud_plugin_version") {
		t.Fatalf("missing plugin version error = %v", err)
	}
}

func TestValidateS3CompatibleEvidenceRequiresSecretFreeBackupFetch(t *testing.T) {
	result := model.DrillResult{Evidence: []model.EvidenceRecord{{
		Command: &model.CommandEvidence{
			Path:       "/opt/pgdrill/bin/wal-g",
			Args:       []string{"backup-fetch", "/restore", "LATEST"},
			ExitStatus: model.ExitStatus{Success: true},
			Env: map[string]string{
				"AWS_ENDPOINT":            "http://minio:9000",
				"AWS_S3_FORCE_PATH_STYLE": "true",
				"WALG_S3_PREFIX":          "s3://pgdrill-walg/integration",
			},
		},
	}}}
	if err := validateS3CompatibleEvidence(result); err != nil {
		t.Fatalf("valid S3-compatible evidence rejected: %v", err)
	}

	result.Evidence[0].Command.Env["AWS_SECRET_ACCESS_KEY"] = "resolved-secret"
	if err := validateS3CompatibleEvidence(result); err == nil ||
		!strings.Contains(err.Error(), "credential") {
		t.Fatalf("credential-field error = %v", err)
	}
	delete(result.Evidence[0].Command.Env, "AWS_SECRET_ACCESS_KEY")

	result.Evidence[0].Command.Env["WALG_FILE_PREFIX"] = "/repository"
	if err := validateS3CompatibleEvidence(result); err == nil ||
		!strings.Contains(err.Error(), "filesystem") {
		t.Fatalf("mixed-storage error = %v", err)
	}
}

func TestValidateTargetDrillReportRequiresMatchingTargetAndReadiness(t *testing.T) {
	entry := Entry{
		Implementation:         "cnpg",
		ImplementationVersions: []string{"1.26.3"},
	}
	result := model.DrillResult{
		Target: model.TargetSpec{Type: model.RestoreTargetKubernetes},
		Checks: []model.Check{{
			Name:   "cnpg-instance-ready",
			Status: model.CheckStatusPassed,
			Attributes: map[string]string{
				"operator_version": "1.26.3",
			},
		}},
	}
	if err := validateTargetDrillReport(entry, result); err != nil {
		t.Fatalf("valid CNPG target report rejected: %v", err)
	}

	result.Checks[0].Attributes["operator_version"] = "1.26.2"
	if err := validateTargetDrillReport(entry, result); err == nil || !strings.Contains(err.Error(), "operator version") {
		t.Fatalf("wrong-operator-version error = %v", err)
	}
	result.Checks[0].Attributes["operator_version"] = "1.26.3"

	result.Target.Type = model.RestoreTargetLocal
	if err := validateTargetDrillReport(entry, result); err == nil || !strings.Contains(err.Error(), "does not match CNPG") {
		t.Fatalf("wrong-target error = %v", err)
	}

	result.Target.Type = model.RestoreTargetKubernetes
	result.Checks = nil
	if err := validateTargetDrillReport(entry, result); err == nil || !strings.Contains(err.Error(), "readiness") {
		t.Fatalf("missing-readiness error = %v", err)
	}
}

func TestValidateTargetDrillReportRequiresBarmanCloudPluginEvidence(t *testing.T) {
	entry := Entry{
		Implementation:         "cnpg",
		ImplementationVersions: []string{"1.29.2"},
		Capabilities:           []string{"barman_cloud_plugin_recovery"},
	}
	result := model.DrillResult{
		Target: model.TargetSpec{Type: model.RestoreTargetKubernetes},
		Backup: model.Backup{Metadata: map[string]string{
			"cnpg_backup_id":           "20260728T012336",
			"cnpg_plugin":              "barman-cloud.cloudnative-pg.io",
			"cnpg_plugin_object_store": "source-backups",
			"cnpg_plugin_version":      "0.13.0",
			"cnpg_recovery_method":     "plugin",
		}},
		Checks: []model.Check{{
			Name:   "cnpg-instance-ready",
			Status: model.CheckStatusPassed,
			Attributes: map[string]string{
				"backup_id":           "20260728T012336",
				"operator_version":    "1.29.2",
				"plugin":              "barman-cloud.cloudnative-pg.io",
				"plugin_object_store": "source-backups",
				"plugin_version":      "0.13.0",
				"recovery_method":     "plugin",
			},
		}},
		Artifacts: []model.ArtifactRef{{
			MediaType:      "application/yaml",
			RedactionState: model.ArtifactRedactionNotRequired,
		}},
	}
	if err := validateTargetDrillReport(entry, result); err != nil {
		t.Fatalf("valid Barman Cloud Plugin evidence rejected: %v", err)
	}

	result.Checks[0].Attributes["backup_id"] = ""
	if err := validateTargetDrillReport(entry, result); err == nil || !strings.Contains(err.Error(), "backup_id") {
		t.Fatalf("missing-backup-ID error = %v", err)
	}
}

func TestCNPGVersionEvidenceRequiresStructuredSuccessfulEvidence(t *testing.T) {
	result := model.DrillResult{
		Evidence: []model.EvidenceRecord{{
			Source: "kubernetes",
			Command: &model.CommandEvidence{
				ExitStatus: model.ExitStatus{Success: true},
				Stdout:     `{"metadata":{"annotations":{"cnpg.io/operatorVersion":"1.26.3"}}}`,
			},
		}},
	}
	if !hasCNPGVersionEvidence(result, "1.26.3") {
		t.Fatal("matching CNPG operator annotation was rejected")
	}
	result.Evidence[0].Command.StdoutTruncated = true
	if hasCNPGVersionEvidence(result, "1.26.3") {
		t.Fatal("truncated CNPG operator evidence was accepted")
	}
	result.Checks = []model.Check{{
		Name:   "cnpg-instance-ready",
		Status: model.CheckStatusPassed,
		Attributes: map[string]string{
			"operator_version": "1.26.3",
		},
	}}
	if !hasCNPGVersionEvidence(result, "1.26.3") {
		t.Fatal("structured readiness version evidence was rejected")
	}
}

func TestPostgreSQLClientVersionFallbackRequiresTwoDistinctTools(t *testing.T) {
	check := func(name string) model.Check {
		return model.Check{Name: name, Status: model.CheckStatusPassed, Message: "PostgreSQL 15.17"}
	}
	checks := []model.Check{check("tool.psql"), check("tool.pg_isready")}
	cnpg := Entry{Component: ComponentTarget, Implementation: "cnpg"}
	if !hasPostgreSQLVersionEvidence(cnpg, checks, "15.17") {
		t.Fatal("two matching CNPG client checks were rejected")
	}
	for _, entry := range []Entry{
		{Component: ComponentTarget, Implementation: "local"},
		{Component: ComponentProvider, Implementation: "wal-g"},
	} {
		if hasPostgreSQLVersionEvidence(entry, checks, "15.17") {
			t.Fatalf("client-only version evidence accepted for %#v", entry)
		}
	}
	checks[1].Status = model.CheckStatusFailed
	if hasPostgreSQLVersionEvidence(cnpg, checks, "15.17") {
		t.Fatal("single matching CNPG client check was accepted")
	}
	checks = append(checks, check("tool.postgres"))
	if !hasPostgreSQLVersionEvidence(Entry{Component: ComponentProvider}, checks, "15.17") {
		t.Fatal("server version check was rejected")
	}
}

func TestParseRejectsUnknownFieldsAndVersionClaimsFromFixtures(t *testing.T) {
	base := `schema_version: pgdrill.compatibility-matrix/v1alpha1
updated_at: "2026-07-21"
entries:
  - id: provider.wal-g.fixture
    component: provider
    implementation: wal-g
    evidence_level: fixture
    capabilities: [catalog_discovery]
    evidence:
      - kind: fixture
        ref: fixture.json
    limitations: [No live repository validation.]
`

	if _, err := Parse([]byte(base + "unknown: true\n")); err == nil || !strings.Contains(err.Error(), "field unknown not found") {
		t.Fatalf("unknown-field error = %v", err)
	}
	withVersion := strings.Replace(base, "    capabilities:", "    implementation_versions: [3.0.0]\n    capabilities:", 1)
	if _, err := Parse([]byte(withVersion)); err == nil || !strings.Contains(err.Error(), "must not make version") {
		t.Fatalf("fixture version-claim error = %v", err)
	}
	withDrillReport := strings.Replace(base, "kind: fixture", "kind: drill_report", 1)
	if _, err := Parse([]byte(withDrillReport)); err == nil || !strings.Contains(err.Error(), "allowed only for field") {
		t.Fatalf("fixture drill-report error = %v", err)
	}
}

func TestValidateReferencesRejectsTraversalAndMissingAnchor(t *testing.T) {
	matrix := Matrix{
		SchemaVersion: CurrentSchemaVersion,
		UpdatedAt:     "2026-07-21",
		Entries: []Entry{{
			ID:             "target.local.controlled",
			Component:      ComponentTarget,
			Implementation: "local",
			EvidenceLevel:  EvidenceLevelControlled,
			Capabilities:   []string{"mutation_reconciliation"},
			Evidence: []EvidenceRef{{
				Kind: EvidenceKindConformanceTest,
				Ref:  "../outside.go",
			}},
			Limitations: []string{"Controlled test only."},
		}},
	}
	if err := matrix.ValidateReferences(t.TempDir()); err == nil || !strings.Contains(err.Error(), "escapes repository root") {
		t.Fatalf("traversal error = %v", err)
	}

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "target_test.go"), []byte("package target\n"), 0o600); err != nil {
		t.Fatalf("write reference: %v", err)
	}
	matrix.Entries[0].Evidence[0].Ref = "target_test.go#TestTargetConformance"
	if err := matrix.ValidateReferences(root); err == nil || !strings.Contains(err.Error(), "was not found") {
		t.Fatalf("missing-anchor error = %v", err)
	}
}

func TestValidateDrillReportRejectsUnprovenClaims(t *testing.T) {
	root := filepath.Clean(filepath.Join("..", ".."))
	payload, err := os.ReadFile(filepath.Join(root, "compatibility", "matrix.yaml"))
	if err != nil {
		t.Fatalf("read committed matrix: %v", err)
	}
	matrix, err := Parse(payload)
	if err != nil {
		t.Fatalf("parse committed matrix: %v", err)
	}

	var field Entry
	for _, entry := range matrix.Entries {
		if entry.ID == "provider.wal-g.field" {
			field = entry
			break
		}
	}
	if field.ID == "" {
		t.Fatal("WAL-G field entry was not found")
	}
	var reportPath string
	for _, evidence := range field.Evidence {
		if evidence.Kind == EvidenceKindDrillReport {
			reportPath = filepath.Join(root, evidence.Ref)
			break
		}
	}
	if reportPath == "" {
		t.Fatal("WAL-G drill report reference was not found")
	}

	wrongCommit := field
	wrongCommit.PGDrillCommits = []string{strings.Repeat("0", 40)}
	if err := validateDrillReport(wrongCommit, reportPath); err == nil || !strings.Contains(err.Error(), "does not match claimed commit") {
		t.Fatalf("wrong-commit error = %v", err)
	}

	wrongToolVersion := field
	wrongToolVersion.ImplementationVersions = []string{"0.0.0"}
	if err := validateDrillReport(wrongToolVersion, reportPath); err == nil || !strings.Contains(err.Error(), "no passed wal-g version check") {
		t.Fatalf("wrong-tool-version error = %v", err)
	}

	for index := range matrix.Entries {
		if matrix.Entries[index].ID == field.ID {
			matrix.Entries[index].PGDrillVersions = append(matrix.Entries[index].PGDrillVersions, "v0.1.1")
			break
		}
	}
	if err := matrix.Validate(); err == nil || !strings.Contains(err.Error(), "one exact") {
		t.Fatalf("ambiguous-field-point error = %v", err)
	}
}
