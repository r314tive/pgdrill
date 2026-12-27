package cnpg

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/artifact"
	"github.com/r314tive/pgdrill/internal/core"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/testkit/conformance"
)

func TestTargetConformance(t *testing.T) {
	conformance.ManagedTarget(t, func(t *testing.T) conformance.ManagedTargetCase {
		spec := testVerifyClusterSpec(t)
		client := &fakeLifecycleClient{instance: Instance{
			PodName:    spec.InstancePodName,
			Host:       spec.Name + "-rw.pgdrill-demo.svc",
			Port:       5432,
			ConnString: "host=/controller/run dbname=postgres user=postgres",
		}}
		identity := model.AttemptIdentity{
			RunID:      t.Name(),
			AttemptID:  "attempt-1",
			SpecDigest: "sha256:" + strings.Repeat("a", 64),
		}
		ownerID, err := identity.OwnershipID()
		if err != nil {
			t.Fatalf("derive ownership id: %v", err)
		}
		spec.OwnershipID = ownerID
		spec.Labels[labelOwnershipID] = ownerID
		attempt := model.AttemptContext{
			Identity: identity,
			Target: model.TargetSpec{
				Type: model.RestoreTargetKubernetes,
			},
			RecoveryTarget: model.RecoveryTarget{Type: model.RecoveryTargetLatest},
		}

		return conformance.ManagedTargetCase{
			NewTarget: func() core.ManagedRestoreTarget {
				return NewVerifyTarget(spec, client, artifact.NewMemoryStore(), LifecycleOptions{CleanupPVC: true})
			},
			Attempt: attempt,
			AfterStart: func() {
				client.ownedCluster = testOwnedCluster(t, spec)
			},
			AfterDestroy: func() {
				client.ownedCluster = OwnedCluster{}
			},
			AssertDestroyed: func(t testing.TB) {
				t.Helper()
				if !slices.Contains(client.calls, "delete-cluster") || !slices.Contains(client.calls, "delete-pvcs") {
					t.Fatalf("owned CNPG resources were not deleted: %v", client.calls)
				}
			},
		}
	})
}

func TestVerifyTargetReportsReadyAndDestroysOwnedTarget(t *testing.T) {
	spec := testVerifyClusterSpec(t)
	client := &fakeLifecycleClient{instance: Instance{
		PodName:         spec.InstancePodName,
		Host:            spec.Name + "-rw.namespace.svc",
		Port:            5432,
		ConnString:      "host=/controller/run dbname=postgres user=postgres",
		OperatorVersion: "1.26.3",
	}}
	target, _, cleanup := boundVerifyTarget(t, spec, client, LifecycleOptions{CleanupPVC: true})

	pg, report, err := target.Start(context.Background())
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if target.Type() != model.RestoreTargetKubernetes {
		t.Fatalf("Type() = %q", target.Type())
	}
	if pg.Host != client.instance.Host || len(report.Checks) != 1 || report.Checks[0].Status != model.CheckStatusPassed {
		t.Fatalf("unexpected start result pg=%#v report=%#v", pg, report)
	}
	if len(report.Artifacts) != 1 || len(report.Evidence) == 0 || len(report.Evidence[0].ArtifactIDs) != 1 || report.Evidence[0].ArtifactIDs[0] != report.Artifacts[0].ID {
		t.Fatalf("manifest artifact was not propagated through target report %#v", report)
	}
	if got := report.Checks[0].Attributes["verify_cluster"]; got != spec.Name {
		t.Fatalf("verify_cluster attribute = %q, want %q", got, spec.Name)
	}
	if got := report.Checks[0].Attributes["operator_version"]; got != client.instance.OperatorVersion {
		t.Fatalf("operator_version attribute = %q, want %q", got, client.instance.OperatorVersion)
	}
	if err := target.BeginOperation(cleanup); err != nil {
		t.Fatalf("BeginOperation(cleanup) error = %v", err)
	}
	if _, err := target.Destroy(context.Background()); err != nil {
		t.Fatalf("Destroy() error = %v", err)
	}
	if !slices.Contains(client.calls, "delete-cluster") || !slices.Contains(client.calls, "delete-pvcs") {
		t.Fatalf("cleanup calls %v", client.calls)
	}
}

func TestVerifyTargetReportsControllerStartFailure(t *testing.T) {
	wantErr := errors.New("create denied")
	spec := testVerifyClusterSpec(t)
	client := &fakeLifecycleClient{createErr: wantErr}
	target, _, _ := boundVerifyTarget(t, spec, client, LifecycleOptions{})

	_, report, err := target.Start(context.Background())
	if !errors.Is(err, wantErr) {
		t.Fatalf("Start() error = %v, want create error", err)
	}
	if len(report.Checks) != 1 || report.Checks[0].Status != model.CheckStatusFailed {
		t.Fatalf("unexpected failed start report %#v", report)
	}
	if report.Checks[0].Message == "" {
		t.Fatal("failed readiness check must retain an error message")
	}
}

func TestVerifyTargetReconcilesOwnedReadyClusterAfterExecutorLoss(t *testing.T) {
	spec := testVerifyClusterSpec(t)
	client := &fakeLifecycleClient{instance: Instance{
		PodName:    spec.InstancePodName,
		Host:       "verify-rw.pgdrill-demo.svc",
		Port:       5432,
		ConnString: "host=/controller/run dbname=postgres user=postgres",
	}}
	target, start, _ := boundVerifyTarget(t, spec, client, LifecycleOptions{})
	client.ownedCluster = testOwnedCluster(t, target.Spec)

	reconciliation, err := target.Reconcile(context.Background(), verifyCheckpoint(start))
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if reconciliation.Disposition != model.ReconciliationCompleted || reconciliation.Postgres == nil || reconciliation.CleanupStartKey != "" {
		t.Fatalf("unexpected reconciliation %#v", reconciliation)
	}
	if len(reconciliation.Report.Checks) != 1 || reconciliation.Report.Checks[0].Status != model.CheckStatusPassed {
		t.Fatalf("unexpected reconciliation report %#v", reconciliation.Report)
	}
	if len(reconciliation.Report.Artifacts) != 1 {
		t.Fatalf("reconciliation did not recover manifest artifact %#v", reconciliation.Report)
	}
	if got, want := client.calls, []string{"find-owned", "wait"}; !slices.Equal(got, want) {
		t.Fatalf("reconciliation calls = %#v, want %#v", got, want)
	}
}

func TestVerifyTargetReconciliationDoesNotCreateMissingCluster(t *testing.T) {
	spec := testVerifyClusterSpec(t)
	client := &fakeLifecycleClient{}
	target, start, cleanup := boundVerifyTarget(t, spec, client, LifecycleOptions{CleanupPVC: true})

	startResult, err := target.Reconcile(context.Background(), verifyCheckpoint(start))
	if err != nil {
		t.Fatalf("Reconcile(start) error = %v", err)
	}
	if startResult.Disposition != model.ReconciliationNotApplied {
		t.Fatalf("start reconciliation = %#v", startResult)
	}
	if err := target.BeginOperation(cleanup); err != nil {
		t.Fatalf("BeginOperation(cleanup) error = %v", err)
	}
	cleanupResult, err := target.Reconcile(context.Background(), verifyCheckpoint(cleanup))
	if err != nil {
		t.Fatalf("Reconcile(cleanup) error = %v", err)
	}
	if cleanupResult.Disposition != model.ReconciliationCompleted {
		t.Fatalf("cleanup reconciliation = %#v", cleanupResult)
	}
	if !slices.Contains(client.calls, "find-owned-pvcs") {
		t.Fatalf("cleanup completion did not observe owned PVCs: %v", client.calls)
	}
	if slices.Contains(client.calls, "create") {
		t.Fatalf("reconciliation invoked create: %v", client.calls)
	}
}

func TestVerifyTargetCleanupReconciliationRejectsPVCsRemainingAfterDeleteError(t *testing.T) {
	wantErr := errors.New("PVC delete timed out")
	spec := testVerifyClusterSpec(t)
	client := &fakeLifecycleClient{
		ownedPVCs:     OwnedPVCs{Items: []OwnedPVC{{Name: spec.Name + "-1"}}},
		deletePVCsErr: wantErr,
	}
	target, _, cleanup := boundVerifyTarget(t, spec, client, LifecycleOptions{CleanupPVC: true})
	target.controller.created = true
	if err := target.BeginOperation(cleanup); err != nil {
		t.Fatalf("BeginOperation(cleanup) error = %v", err)
	}

	_, err := target.Destroy(context.Background())
	if !errors.Is(err, wantErr) {
		t.Fatalf("Destroy() error = %v, want PVC delete error", err)
	}
	reconciliation, err := target.Reconcile(context.Background(), verifyCheckpoint(cleanup))
	if err != nil {
		t.Fatalf("Reconcile(cleanup) error = %v", err)
	}
	if reconciliation.Disposition != model.ReconciliationNotApplied {
		t.Fatalf("cleanup reconciliation = %#v, want not applied", reconciliation)
	}
	if got, want := client.calls, []string{"find-owned", "find-owned-pvcs", "delete-cluster", "find-owned", "find-owned-pvcs", "delete-pvcs", "find-owned", "find-owned-pvcs"}; !slices.Equal(got, want) {
		t.Fatalf("cleanup and reconciliation calls = %#v, want %#v", got, want)
	}
}

func TestVerifyTargetCleanupReconciliationFailsClosedOnPVCObservationError(t *testing.T) {
	wantErr := errors.New("PVC observation denied")
	spec := testVerifyClusterSpec(t)
	client := &fakeLifecycleClient{findPVCsErr: wantErr}
	target, _, cleanup := boundVerifyTarget(t, spec, client, LifecycleOptions{CleanupPVC: true})
	if err := target.BeginOperation(cleanup); err != nil {
		t.Fatalf("BeginOperation(cleanup) error = %v", err)
	}

	reconciliation, err := target.Reconcile(context.Background(), verifyCheckpoint(cleanup))
	if !errors.Is(err, wantErr) {
		t.Fatalf("Reconcile(cleanup) error = %v, want PVC observation error", err)
	}
	if reconciliation.Disposition == model.ReconciliationCompleted {
		t.Fatalf("unknown PVC state must not complete reconciliation: %#v", reconciliation)
	}
	if got, want := client.calls, []string{"find-owned", "find-owned-pvcs"}; !slices.Equal(got, want) {
		t.Fatalf("reconciliation calls = %#v, want %#v", got, want)
	}
}

func TestVerifyTargetUnknownReconciliationRetainsManifestArtifact(t *testing.T) {
	spec := testVerifyClusterSpec(t)
	client := &fakeLifecycleClient{
		ownedCluster: testOwnedCluster(t, spec),
		waitErr:      errors.New("readiness observation timed out"),
	}
	target, start, _ := boundVerifyTarget(t, spec, client, LifecycleOptions{})
	client.ownedCluster = testOwnedCluster(t, target.Spec)

	reconciliation, err := target.Reconcile(context.Background(), verifyCheckpoint(start))
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if reconciliation.Disposition != model.ReconciliationUnknown || len(reconciliation.Report.Artifacts) != 1 {
		t.Fatalf("unexpected reconciliation %#v", reconciliation)
	}
	foundLink := false
	for _, evidence := range reconciliation.Report.Evidence {
		if len(evidence.ArtifactIDs) == 1 && evidence.ArtifactIDs[0] == reconciliation.Report.Artifacts[0].ID {
			foundLink = true
		}
	}
	if !foundLink {
		t.Fatalf("unknown reconciliation lost manifest provenance %#v", reconciliation.Report)
	}
}

func verifyCheckpoint(operation model.Operation) model.OperationCheckpoint {
	now := time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC)
	return model.OperationCheckpoint{
		SchemaVersion: model.CurrentOperationCheckpointSchemaVersion,
		Operation:     operation,
		State:         model.OperationStateIntent,
		StartedAt:     now,
		UpdatedAt:     now,
	}
}

func boundVerifyTarget(t *testing.T, spec VerifyClusterSpec, client Client, options LifecycleOptions) (*VerifyTarget, model.Operation, model.Operation) {
	t.Helper()
	identity := model.AttemptIdentity{
		RunID:      "run-1",
		AttemptID:  "attempt-1",
		SpecDigest: "sha256:" + strings.Repeat("a", 64),
	}
	ownerID, err := identity.OwnershipID()
	if err != nil {
		t.Fatalf("OwnershipID() error = %v", err)
	}
	spec.OwnershipID = ownerID
	spec.Labels[labelOwnershipID] = ownerID
	target := NewVerifyTarget(spec, client, artifact.NewMemoryStore(), options)
	attempt := model.AttemptContext{Identity: identity, Target: model.TargetSpec{Type: model.RestoreTargetKubernetes}}
	if err := target.BindAttempt(attempt); err != nil {
		t.Fatalf("BindAttempt() error = %v", err)
	}
	start, err := model.NewOperation(identity, model.DrillStageTargetStart, model.OperationManagedStart, "start-managed-target", 0)
	if err != nil {
		t.Fatalf("NewOperation(start) error = %v", err)
	}
	cleanup, err := model.NewOperation(identity, model.DrillStageTargetCleanup, model.OperationTargetCleanup, "cleanup-target", 1)
	if err != nil {
		t.Fatalf("NewOperation(cleanup) error = %v", err)
	}
	if err := target.BeginOperation(start); err != nil {
		t.Fatalf("BeginOperation(start) error = %v", err)
	}
	return target, start, cleanup
}

func TestReconcileStartCleanupHandoff(t *testing.T) {
	for _, mode := range []string{"late-ready", "replaced", "foreign-pod", "no-endpoint", "already-cleaned", "delete-uncertain", "delete-unconfirmed-absent"} {
		t.Run(mode, func(t *testing.T) {
			client := &fakeLifecycleClient{waitErr: errors.New("first wait interrupted"), instance: Instance{ConnString: DefaultPodConnString}}
			if strings.HasPrefix(mode, "delete-") {
				client.deleteClusterErr = errors.New("delete acknowledgement lost")
			}
			target, start, cleanup := boundVerifyTarget(t, testVerifyClusterSpec(t), client, LifecycleOptions{CleanupOnFail: mode == "already-cleaned" || strings.HasPrefix(mode, "delete-")})
			if _, _, err := target.Start(t.Context()); err == nil {
				t.Fatal("expected interrupted start")
			}
			client.waitErr = nil
			switch mode {
			case "delete-unconfirmed-absent":
				client.ownedCluster = OwnedCluster{}
			case "replaced":
				client.ownedCluster.UID = "replacement"
				client.instance.ClusterUID = "replacement"
			case "foreign-pod":
				client.instance.ClusterUID = "different"
			case "no-endpoint":
				client.instance.ConnString = ""
			}
			rec, err := target.Reconcile(t.Context(), verifyCheckpoint(start))
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(mode, "delete-") && rec.Disposition != model.ReconciliationUnknown {
				t.Fatalf("unconfirmed deletion resolved as %s", rec.Disposition)
			}
			if mode == "late-ready" {
				if rec.Disposition != model.ReconciliationCompleted || rec.CleanupStartKey != start.Key {
					t.Fatalf("missing handoff: %#v", rec)
				}
				if err := target.BeginOperation(cleanup); err != nil {
					t.Fatal(err)
				}
				if _, err := target.Destroy(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else if rec.CleanupStartKey != "" || rec.Disposition == model.ReconciliationCompleted {
				t.Fatalf("unexpected handoff: %#v", rec)
			}
			deletes := 0
			for _, call := range client.calls {
				if call == "delete-cluster" {
					deletes++
				}
			}
			want := 0
			if mode == "late-ready" || mode == "already-cleaned" || strings.HasPrefix(mode, "delete-") {
				want = 1
			}
			if deletes != want {
				t.Fatalf("calls=%v want %d deletes", client.calls, want)
			}
		})
	}
}

func TestFailedStartBeforeCreateCannotAcquireCleanup(t *testing.T) {
	client := &fakeLifecycleClient{instance: Instance{ConnString: DefaultPodConnString}}
	target, start, _ := boundVerifyTarget(t, testVerifyClusterSpec(t), client, LifecycleOptions{})
	client.ownedCluster = testOwnedCluster(t, target.Spec)
	sink := target.controller.Artifacts
	target.controller.Artifacts = nil
	if _, _, err := target.Start(t.Context()); err == nil {
		t.Fatal("expected failure before create")
	}
	target.controller.Artifacts = sink
	rec, err := target.Reconcile(t.Context(), verifyCheckpoint(start))
	if err != nil || rec.CleanupStartKey != "" || target.controller.created || slices.Contains(client.calls, "create") {
		t.Fatalf("unexpected authority after failed start: %+v, %v, %v", rec, err, client.calls)
	}
}
