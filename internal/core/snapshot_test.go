package core

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

func TestEngineOwnsValidatedRestorePlan(t *testing.T) {
	target := &fakeTarget{}
	engine, req, p := nativeAssuranceFixture(target)
	step := &p.plan.Steps[0]
	step.Name = "wal-g-backup-fetch"
	selected := p.catalog.Backups[0].ProviderID
	step.Command.Redactions = []string{"private"}
	engine.EventSink = EventSinkFunc(func(_ context.Context, ev model.RunEvent) error {
		if ev.Type == model.RunEventStageStarted && ev.Stage == model.DrillStageTargetPreparation {
			step.Command.Args[2] = "other_subject"
			step.Command.Redactions[0] = "changed"
			step.Command.Env["WALG_FILE_PREFIX"] = "/archives/source-b"
			p.plan.Runtime.Environment["WALG_FILE_PREFIX"] = "/archives/source-b"
		}
		return nil
	})
	var executed bool
	target.executeEvidence = func(s model.RestoreStep, at time.Time) []model.EvidenceRecord {
		executed = true
		if s.Command.Args[2] != selected || len(s.Command.Redactions) != 1 || s.Command.Redactions[0] != "private" ||
			s.Command.Env["WALG_FILE_PREFIX"] != "/archives/source-a" {
			t.Fatal("command or redactions changed after validation")
		}
		r := testExecutedCommand(s, at)
		return []model.EvidenceRecord{r}
	}
	if _, err := engine.Run(t.Context(), req); err != nil || !executed {
		t.Fatalf("executed=%t err=%v", executed, err)
	}
}

type mutatingCatalogValidator struct {
	BackupCatalogValidator
	at time.Time
}

func (v mutatingCatalogValidator) ValidateCatalog(ctx context.Context, c model.BackupCatalog, b model.Backup, target model.RecoveryTarget) (model.CheckReport, error) {
	*c.Backups[0].FinishedAt = v.at
	*b.FinishedAt = v.at
	return v.BackupCatalogValidator.ValidateCatalog(ctx, c, b, target)
}

func TestPolicyUsesBackupAtDiscovery(t *testing.T) {
	limit := model.RecoveryPolicy{MaximumBackupAge: "1h"}
	for _, mode := range []string{"managed", "native", "validator"} {
		t.Run(mode, func(t *testing.T) {
			var r model.DrillResult
			var err error
			var discovered time.Time
			if mode == "managed" {
				target := &fakeManagedTarget{}
				res := &fakeManagedResolver{resolution: managedResolution(target, &fakePostRestoreChecker{})}
				req := managedRequestWithPolicy(t, managedRequest("policy"), limit)
				engine := managedEngineForTest(ManagedEngine{Resolver: res, Checkpoints: checkpoint.NewMemoryStore()})
				discovered = engine.Clock().Add(-24 * time.Hour)
				retained := discovered
				res.resolution.Backup.FinishedAt = &retained
				target.destroyHook = func() { retained = engine.Clock().Add(-time.Minute) }
				r, err = engine.Run(t.Context(), req)
			} else {
				target := &fakeTarget{}
				engine, req, p := nativeAssuranceFixture(target)
				req = nativeRequestWithPolicy(t, req, limit)
				discovered = engine.Clock().Add(-24 * time.Hour)
				retained := discovered
				p.catalog.Backups[0].FinishedAt = &retained
				if mode == "validator" {
					engine.CatalogValidator = mutatingCatalogValidator{engine.CatalogValidator, engine.Clock().Add(-time.Minute)}
				} else {
					target.destroyHook = func() { retained = engine.Clock().Add(-time.Minute) }
				}
				r, err = engine.Run(t.Context(), req)
			}
			if err == nil || r.Status != model.DrillStatusFailed || r.Backup.FinishedAt == nil || !r.Backup.FinishedAt.Equal(discovered) || r.PolicyEvaluation == nil || r.PolicyEvaluation.Verdicts[2].Status != model.PolicyVerdictFailed {
				t.Fatalf("status=%s finished=%v err=%v", r.Status, r.Backup.FinishedAt, err)
			}
			if err := report.ValidateProduced(r); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type reusingReconcileTarget struct {
	*fakeTarget
	hook func()
}

func (s reusingReconcileTarget) Reconcile(ctx context.Context, op model.OperationCheckpoint) (model.OperationReconciliation, error) {
	if op.Operation.Kind == model.OperationRestoreStep {
		s.hook()
	}
	return model.OperationReconciliation{Disposition: model.ReconciliationCompleted}, nil
}
func TestReconcileCannotRewriteReturnedCommand(t *testing.T) {
	target := &fakeTarget{executeErrStep: "wal-g-backup-fetch"}
	engine, req, p := nativeAssuranceFixture(target)
	selected := p.catalog.Backups[0].ProviderID
	step := &p.plan.Steps[0]
	step.Name = "wal-g-backup-fetch"
	var retained *model.CommandEvidence
	target.executeEvidence = func(s model.RestoreStep, at time.Time) []model.EvidenceRecord {
		r := testExecutedCommand(s, at)
		retained = r.Command
		retained.Args = []string{"backup-fetch", p.plan.Runtime.DataDirectory, "other_subject"}
		return []model.EvidenceRecord{r}
	}
	engine.Target = reusingReconcileTarget{target, func() { retained.Args[2] = selected }}
	r, err := engine.Run(t.Context(), req)
	t.Logf("status=%v err=%v validation=%v calls=%v", r.Status, err, report.ValidateProduced(r), target.calls)
	if err == nil || r.Status != model.DrillStatusFailed || slices.Contains(target.calls, "start") {
		t.Error("single target rewrote its returned command arguments on Reconcile")
	}
}
