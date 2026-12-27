package core

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/evidence/catalog"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/recoveryproof"
	"github.com/r314tive/pgdrill/internal/report"
	"github.com/r314tive/pgdrill/internal/runspec"
)

func requireWALGFailure(t *testing.T, engine Engine, req DrillRequest, stage model.DrillStage, calls ...string) error {
	t.Helper()
	result, err := engine.Run(t.Context(), req)
	if err == nil || result.Status != model.DrillStatusFailed || result.Failure == nil || result.Failure.Stage != stage {
		t.Fatalf("want failure at %s, got %s %+v, err=%v", stage, result.Status, result.Failure, err)
	}
	if got := engine.Target.(*fakeTarget).calls; !slices.Equal(got, calls) {
		t.Fatalf("target calls = %v, want %v", got, calls)
	}
	if engine.Probes[0].(*fakeProbe).calls != 0 {
		t.Fatal("user probe ran before the restored cluster was identified")
	}
	if validationErr := report.ValidateProduced(result); validationErr != nil {
		t.Fatalf("invalid failure report: %v", validationErr)
	}
	return err
}

func TestEngineWALGRequiresReproducibleSelection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*model.Backup, *model.CommandEvidence)
	}{
		{"truncated list", func(_ *model.Backup, c *model.CommandEvidence) { c.StdoutTruncated = true }},
		{"wrong list arguments", func(_ *model.Backup, c *model.CommandEvidence) { c.Args = []string{"backup-list", "--json"} }},
		{"no repository", func(_ *model.Backup, c *model.CommandEvidence) { c.Env = nil }},
		{"repository differs from spec", func(_ *model.Backup, c *model.CommandEvidence) { c.Env["WALG_FILE_PREFIX"] = "/archives/source-b" }},
		{"same name different cluster", func(b *model.Backup, _ *model.CommandEvidence) { b.SystemIdentifier = "7667423550434684972" }},
		{"missing system identifier", func(b *model.Backup, c *model.CommandEvidence) {
			b.SystemIdentifier = ""
			c.Stdout = `[{"backup_name":"base_1"}]`
		}},
		{"zero system identifier", func(b *model.Backup, c *model.CommandEvidence) {
			b.SystemIdentifier = "0"
			c.Stdout = `[{"backup_name":"base_1","system_identifier":0}]`
		}},
		{"another backup is newer", func(_ *model.Backup, c *model.CommandEvidence) {
			c.Stdout = `[{"backup_name":"base_1","system_identifier":7667423550434684971},{"backup_name":"base_2","system_identifier":7667423550434684971,"finish_time":"2025-01-03T00:00:00Z"}]`
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, req, provider := nativeAssuranceFixture(&fakeTarget{})
			list := testWALGDiscovery("discovery", provider.catalog.Backups, engine.Clock())
			tc.change(&provider.catalog.Backups[0], list.Command)
			list.Command.StdoutBytes = int64(len(list.Command.Stdout))
			provider.catalog.Evidence = []model.EvidenceRecord{list}
			requireWALGFailure(t, engine, req, model.DrillStageBackupSelection)
			if !slices.Equal(provider.calls, []string{"discover"}) {
				t.Fatalf("unexpected provider calls %v", provider.calls)
			}
		})
	}
}

func TestEngineWALGRejectsCommandDrift(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*model.CommandEvidence)
	}{
		{"repository", func(cmd *model.CommandEvidence) { cmd.Env["WALG_FILE_PREFIX"] = "/archives/source-b" }},
		{"binary", func(cmd *model.CommandEvidence) { cmd.Path = "/other/wal-g" }},
		{"resolved binary", func(cmd *model.CommandEvidence) { cmd.ResolvedPath = "/other/wal-g" }},
		{"working directory", func(cmd *model.CommandEvidence) { cmd.WorkDir = "/other" }},
	} {
		t.Run("verify/"+tc.name, func(t *testing.T) {
			engine, req, provider := nativeAssuranceFixture(&fakeTarget{})
			validation, err := provider.ValidateCatalog(t.Context(), provider.catalog, provider.catalog.Backups[0], req.Spec.Document().RecoveryTarget)
			if err != nil {
				t.Fatal(err)
			}
			tc.change(validation.Evidence[0].Command)
			provider.validateReport = validation
			provider.calls = nil
			requireWALGFailure(t, engine, req, model.DrillStageCatalogValidation)
			if !slices.Equal(provider.calls, []string{"discover", "validate"}) {
				t.Fatalf("unexpected provider calls %v", provider.calls)
			}
		})
		t.Run("fetch/"+tc.name, func(t *testing.T) {
			target := &fakeTarget{}
			engine, req, _ := nativeAssuranceFixture(target)
			target.executeEvidence = func(step model.RestoreStep, at time.Time) []model.EvidenceRecord {
				e := testExecutedCommand(step, at)
				tc.change(e.Command)
				return []model.EvidenceRecord{e}
			}
			requireWALGFailure(t, engine, req, model.DrillStageRestoreExecution, "prepare", "execute:restore", "destroy")
		})
	}
}

func TestEngineWALGBindsS3EndpointButAllowsTargetVariables(t *testing.T) {
	for _, endpoint := range []string{"https://storage-a.invalid", "https://storage-b.invalid"} {
		t.Run(endpoint, func(t *testing.T) {
			target := &fakeTarget{}
			engine, req, provider := nativeAssuranceFixture(target)
			repo := map[string]string{"WALG_S3_PREFIX": "s3://db/main", "AWS_ENDPOINT": "https://storage-a.invalid"}
			doc := req.Spec.Document()
			doc.Source.ArchiveDigest = catalog.RepositoryDigest(repo)
			spec, err := runspec.New(doc)
			if err != nil {
				t.Fatal(err)
			}
			req.Spec = spec
			list := testWALGDiscovery("discovery", provider.catalog.Backups, engine.Clock())
			list.Command.Env = maps.Clone(repo)
			provider.catalog.Evidence = []model.EvidenceRecord{list}
			validation, err := provider.ValidateCatalog(t.Context(), provider.catalog, provider.catalog.Backups[0], doc.RecoveryTarget)
			if err != nil {
				t.Fatal(err)
			}
			validation.Evidence[0].Command.Env = maps.Clone(repo)
			provider.validateReport = validation
			provider.plan.Runtime.Environment = maps.Clone(repo)
			provider.plan.Steps[0].Command.Env = maps.Clone(repo)
			target.executeEvidence = func(step model.RestoreStep, at time.Time) []model.EvidenceRecord {
				r := testExecutedCommand(step, at)
				r.Command.Env["PGUSER"] = "restore"
				r.Command.Env["AWS_ENDPOINT"] = endpoint
				return []model.EvidenceRecord{r}
			}
			if endpoint != repo["AWS_ENDPOINT"] {
				requireWALGFailure(t, engine, req, model.DrillStageRestoreExecution, "prepare", "execute:restore", "destroy")
				return
			}
			if result, err := engine.Run(t.Context(), req); err != nil || result.Status != model.DrillStatusPassed {
				t.Fatalf("same S3 archive with target PGUSER: %s, %v", result.Status, err)
			}
		})
	}
}

func TestEngineWALGRejectsPlanDriftBeforePrepare(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*model.RestorePlan)
	}{
		{"fetch repository", func(p *model.RestorePlan) { p.Steps[0].Command.Env["WALG_FILE_PREFIX"] = "/archives/source-b" }},
		{"fetch executable", func(p *model.RestorePlan) { p.Steps[0].Command.Path = "/other/wal-g" }},
		{"fetch working directory", func(p *model.RestorePlan) { p.Steps[0].Command.WorkDir = "/other" }},
		{"recovery repository", func(p *model.RestorePlan) { p.Runtime.Environment["WALG_FILE_PREFIX"] = "/archives/source-b" }},
		{"changed directory", func(p *model.RestorePlan) {
			p.Runtime.DataDirectory = "/other/data"
			p.Steps[0].Command.Args[1] = p.Runtime.DataDirectory
		}},
		{"missing fetch", func(p *model.RestorePlan) { p.Steps[0].Command = fakeRestoreCommand() }},
		{"second fetch", func(p *model.RestorePlan) {
			second := p.Steps[0].Clone()
			second.Name = "restore-again"
			p.Steps = append(p.Steps, second)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, req, provider := nativeAssuranceFixture(&fakeTarget{})
			tc.change(&provider.plan)
			requireWALGFailure(t, engine, req, model.DrillStageRestorePlanning)
		})
	}
}

func TestEngineWALGRejectsDifferentPostgresBeforeUserProbes(t *testing.T) {
	for _, field := range []string{"system_identifier", "data_directory", "port", "query", "launch archive"} {
		t.Run(field, func(t *testing.T) {
			target := &fakeTarget{}
			engine, req, provider := nativeAssuranceFixture(target)
			pg := model.RunningPostgres{ObserveSystem: true, DataDirectory: provider.plan.Runtime.DataDirectory, Port: 55432}
			proof := testRecoveryProof(req.Spec.Document().RecoveryTarget, engine.Clock(), pg)
			cmd := proof.Evidence[0].Command
			obs, err := recoveryproof.ParseObservation([]byte(cmd.Stdout))
			if err != nil {
				t.Fatal(err)
			}
			switch field {
			case "system_identifier":
				obs.SystemIdentifier = "7667423550434684972"
			case "data_directory":
				obs.DataDirectory = "/other/data"
			case "port":
				obs.Port = "55431"
			case "query":
				cmd.Args[8] = "SELECT 1"
			case "launch archive":
				target.startEvidence = func(at time.Time) []model.EvidenceRecord {
					r := testRuntimeEvidenceAt("start", string(model.RestoreTargetLocal), "postgres-start", at)
					r.Attributes["data_directory"] = pg.DataDirectory
					r.Attributes["port"] = "55432"
					r.Attributes["archive_digest"] = catalog.RepositoryDigest(map[string]string{"WALG_FILE_PREFIX": "/archives/source-b"})
					return []model.EvidenceRecord{r}
				}
			}
			payload, err := json.Marshal(obs)
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stdout, cmd.StdoutBytes = string(payload), int64(len(payload))
			target.verifyReport = proof
			err = requireWALGFailure(t, engine, req, model.DrillStageProbeExecution, "prepare", "execute:restore", "start", "verify-recovery", "destroy")
			if field == "system_identifier" && !strings.Contains(err.Error(), field) {
				t.Fatalf("expected a system identifier mismatch, got %v", err)
			}
		})
	}
}

func TestArchiveContentRequiresLaunchVerifier(t *testing.T) {
	engine, req, _ := nativeAssuranceFixture(&fakeTarget{})
	doc := req.Spec.Document()
	doc.Source.ArchiveContentDigest = "sha256:" + strings.Repeat("a", 64)
	spec, err := runspec.New(doc)
	if err != nil {
		t.Fatal(err)
	}
	req.Spec = spec
	if err := requireWALGFailure(t, engine, req, model.DrillStageRequestValidation); !strings.Contains(err.Error(), "archive content") {
		t.Fatal(err)
	}
}
