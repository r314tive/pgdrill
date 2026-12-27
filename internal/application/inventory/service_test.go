package inventory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/planner"
)

func TestServiceReplacesAndReadsCompleteTypedFleet(t *testing.T) {
	store := openServiceStore(t)
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	current, err := service.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if current.Configured || current.Generation != 0 {
		t.Fatalf("initial Current() = %+v", current)
	}

	committed, err := service.Replace(context.Background(), ReplaceRequest{
		ExpectedGeneration: 0,
		ActorID:            "operator-1",
		Reason:             "initial fleet",
		Fleet:              testFleet(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !committed.Configured || committed.Generation != 1 || committed.UpdatedAt.IsZero() {
		t.Fatalf("committed snapshot = %+v", committed)
	}
	if len(committed.Fleet.Sources) != 2 || len(committed.Fleet.TargetPools) != 1 ||
		len(committed.Fleet.ProbeProfiles) != 1 || len(committed.Fleet.RecoveryPolicies) != 1 ||
		len(committed.Fleet.DrillSets) != 1 {
		t.Fatalf("committed fleet has unexpected resource counts: %+v", committed.Fleet)
	}
	assertFleetRevisions(t, committed.Fleet)
	if _, err := planner.Build(committed.Fleet); err != nil {
		t.Fatalf("Build(committed fleet) error = %v", err)
	}

	raw, err := store.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(raw.Heads) != 7 {
		t.Fatalf("durable heads = %d, want 7", len(raw.Heads))
	}
	for _, head := range raw.Heads {
		if head.Deleted {
			t.Fatalf("initial head is tombstoned: %+v", head)
		}
		if bytesContainRevision(head.Payload, head.Revision) {
			t.Fatalf("resource payload stores its own revision: %s/%s", head.Kind, head.ID)
		}
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestServiceEquivalentReplacementIsNoOp(t *testing.T) {
	store := openServiceStore(t)
	service, _ := New(store)
	first, err := service.Replace(context.Background(), ReplaceRequest{
		ExpectedGeneration: 0,
		ActorID:            "operator-1",
		Fleet:              testFleet(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	fleet := testFleet(t)
	reverseSources(fleet.Sources)
	reverseTargets(fleet.TargetPools[0].Targets)
	second, err := service.Replace(context.Background(), ReplaceRequest{
		ExpectedGeneration: 1,
		ActorID:            "operator-2",
		Reason:             "equivalent order",
		Fleet:              fleet,
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.Generation != first.Generation || !second.UpdatedAt.Equal(first.UpdatedAt) {
		t.Fatalf("equivalent replacement advanced generation: %+v -> %+v", first, second)
	}
	events, err := store.InventoryAudit(context.Background(), 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("equivalent replacement created %d audit events, want 1", len(events))
	}
}

func TestServiceReplaceDoesNotMutateRequestFleet(t *testing.T) {
	store := openServiceStore(t)
	service, _ := New(store)
	fleet := testFleet(t)
	reverseSources(fleet.Sources)
	reverseTargets(fleet.TargetPools[0].Targets)
	before, err := json.Marshal(fleet)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Replace(context.Background(), ReplaceRequest{
		ExpectedGeneration: 0,
		ActorID:            "operator-1",
		Fleet:              fleet,
	}); err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(fleet)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("Replace() mutated request fleet\nbefore: %s\nafter:  %s", before, after)
	}
}

func TestServiceVersionsOnlyChangedResourcesAndTombstonesOmissions(t *testing.T) {
	store := openServiceStore(t)
	service, _ := New(store)
	first, err := service.Replace(context.Background(), ReplaceRequest{
		ExpectedGeneration: 0,
		ActorID:            "operator-1",
		Fleet:              testFleet(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	firstSourceRevision := first.Fleet.Sources[0].Revision
	firstPolicyRevision := first.Fleet.RecoveryPolicies[0].Revision

	fleet := testFleet(t)
	fleet.Sources = fleet.Sources[:1]
	fleet.RecoveryPolicies[0].Assertions.MaximumRTO = "30m"
	second, err := service.Replace(context.Background(), ReplaceRequest{
		ExpectedGeneration: 1,
		ActorID:            "operator-2",
		Reason:             "tighten policy and remove source",
		Fleet:              fleet,
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.Generation != 2 {
		t.Fatalf("generation = %d, want 2", second.Generation)
	}
	if second.Fleet.Sources[0].Revision != firstSourceRevision {
		t.Fatalf("unchanged source revision changed: %q != %q", second.Fleet.Sources[0].Revision, firstSourceRevision)
	}
	if second.Fleet.RecoveryPolicies[0].Revision == firstPolicyRevision {
		t.Fatal("changed policy retained previous revision")
	}
	raw, err := store.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tombstones := 0
	for _, head := range raw.Heads {
		if head.Kind == kindBackupSource && head.ID == "prod/ledger" && head.Deleted {
			tombstones++
		}
	}
	if tombstones != 1 {
		t.Fatalf("source tombstones = %d, want 1", tombstones)
	}
	events, err := store.InventoryAudit(context.Background(), 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("second-generation events = %d, want 1", len(events))
	}
	var changes []map[string]any
	if err := json.Unmarshal(events[0].Changes, &changes); err != nil {
		t.Fatal(err)
	}
	if len(changes) != 2 {
		t.Fatalf("second-generation changes = %d, want policy update plus source tombstone", len(changes))
	}
}

func TestServiceRejectsInvalidFleetBeforeStoreMutation(t *testing.T) {
	store := openServiceStore(t)
	service, _ := New(store)

	tests := []struct {
		name   string
		mutate func(*planner.Fleet)
		want   string
	}{
		{
			name: "caller revision",
			mutate: func(fleet *planner.Fleet) {
				fleet.Sources[0].Revision = "caller-assigned"
			},
			want: "revision must be empty",
		},
		{
			name: "caller target revision",
			mutate: func(fleet *planner.Fleet) {
				fleet.TargetPools[0].Targets[0].Revision = "caller-assigned"
			},
			want: "revision must be empty",
		},
		{
			name: "broken reference",
			mutate: func(fleet *planner.Fleet) {
				fleet.DrillSets[0].RecoveryPolicy = "missing"
			},
			want: "unknown recovery policy",
		},
		{
			name: "secret-shaped unknown field impossible in typed model",
			mutate: func(fleet *planner.Fleet) {
				fleet.Sources[0].Driver = ""
			},
			want: "driver",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fleet := testFleet(t)
			test.mutate(&fleet)
			_, err := service.Replace(context.Background(), ReplaceRequest{
				ExpectedGeneration: 0,
				ActorID:            "operator-1",
				Fleet:              fleet,
			})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Replace() error = %v, want %q", err, test.want)
			}
			current, currentErr := service.Current(context.Background())
			if currentErr != nil {
				t.Fatal(currentErr)
			}
			if current.Generation != 0 || current.Configured {
				t.Fatalf("invalid replacement mutated inventory: %+v", current)
			}
		})
	}
}

func TestServiceRejectsGenerationConflictAndUnknownStoredKind(t *testing.T) {
	t.Run("generation conflict", func(t *testing.T) {
		store := openServiceStore(t)
		service, _ := New(store)
		if _, err := service.Replace(context.Background(), ReplaceRequest{
			ExpectedGeneration: 0,
			ActorID:            "operator-1",
			Fleet:              testFleet(t),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := service.Replace(context.Background(), ReplaceRequest{
			ExpectedGeneration: 0,
			ActorID:            "operator-2",
			Fleet:              testFleet(t),
		}); !errors.Is(err, controllerstore.ErrInventoryConflict) {
			t.Fatalf("Replace() error = %v, want ErrInventoryConflict", err)
		}
	})

	t.Run("unknown durable kind", func(t *testing.T) {
		store := openServiceStore(t)
		if _, err := store.ReplaceInventory(
			context.Background(),
			0,
			"operator-1",
			"unsupported",
			[]controllerstore.InventoryResourceInput{{
				Kind:    "future-resource",
				ID:      "resource-1",
				Payload: json.RawMessage(`{"value":1}`),
			}},
		); err != nil {
			t.Fatal(err)
		}
		service, _ := New(store)
		if _, err := service.Current(context.Background()); err == nil ||
			!strings.Contains(err.Error(), "unsupported controller inventory kind") {
			t.Fatalf("Current() error = %v, want unsupported kind", err)
		}
	})
}

func TestTypedInventorySurvivesVerifiedBackupAndOfflineRestore(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	store, err := controllerstore.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	service, _ := New(store)
	original, err := service.Replace(context.Background(), ReplaceRequest{
		ExpectedGeneration: 0,
		ActorID:            "operator-1",
		Reason:             "original",
		Fleet:              testFleet(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	backup, err := store.Backup(context.Background(), filepath.Join(t.TempDir(), "backup"))
	if err != nil {
		t.Fatal(err)
	}
	changedFleet := testFleet(t)
	changedFleet.RecoveryPolicies[0].Assertions.MaximumRTO = "5m"
	changed, err := service.Replace(context.Background(), ReplaceRequest{
		ExpectedGeneration: 1,
		ActorID:            "operator-2",
		Reason:             "changed",
		Fleet:              changedFleet,
	})
	if err != nil {
		t.Fatal(err)
	}
	if changed.Fleet.RecoveryPolicies[0].Revision == original.Fleet.RecoveryPolicies[0].Revision {
		t.Fatal("test update did not change policy revision")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := controllerstore.Restore(
		context.Background(),
		root,
		backup.ManifestPath,
		filepath.Join(t.TempDir(), "rollback"),
	); err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	restoredStore, err := controllerstore.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer restoredStore.Close() //nolint:errcheck
	restoredService, _ := New(restoredStore)
	restored, err := restoredService.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if restored.Generation != original.Generation ||
		restored.Fleet.RecoveryPolicies[0].Revision != original.Fleet.RecoveryPolicies[0].Revision {
		t.Fatalf("restored snapshot = %+v, want original generation/revision", restored)
	}
	if err := restoredStore.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() after restore error = %v", err)
	}
}

func TestServiceInitializationAndClosedStoreErrors(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("New(nil) succeeded")
	}
	var nilService *Service
	if _, err := nilService.Current(context.Background()); err == nil {
		t.Fatal("nil Service.Current() succeeded")
	}
	if _, err := nilService.Replace(context.Background(), ReplaceRequest{}); err == nil {
		t.Fatal("nil Service.Replace() succeeded")
	}
	store := openServiceStore(t)
	service, _ := New(store)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Current(context.Background()); !errors.Is(err, controllerstore.ErrClosed) {
		t.Fatalf("Current() error = %v, want ErrClosed", err)
	}
}

func testFleet(t *testing.T) planner.Fleet {
	t.Helper()
	fleet, err := planner.LoadFile(filepath.Join("..", "..", "planner", "testdata", "fleet.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	clearFleetRevisions(&fleet)
	return fleet
}

func clearFleetRevisions(fleet *planner.Fleet) {
	for index := range fleet.Sources {
		fleet.Sources[index].Revision = ""
	}
	for poolIndex := range fleet.TargetPools {
		fleet.TargetPools[poolIndex].Revision = ""
		for targetIndex := range fleet.TargetPools[poolIndex].Targets {
			fleet.TargetPools[poolIndex].Targets[targetIndex].Revision = ""
		}
	}
	for index := range fleet.ProbeProfiles {
		fleet.ProbeProfiles[index].Revision = ""
	}
	for index := range fleet.RecoveryPolicies {
		fleet.RecoveryPolicies[index].Revision = ""
	}
	for index := range fleet.DrillSets {
		fleet.DrillSets[index].Revision = ""
	}
}

func assertFleetRevisions(t *testing.T, fleet planner.Fleet) {
	t.Helper()
	assert := func(field, value string) {
		t.Helper()
		if !strings.HasPrefix(value, "sha256:") || len(value) != 71 {
			t.Errorf("%s revision = %q, want sha256 digest", field, value)
		}
	}
	for _, source := range fleet.Sources {
		assert("source "+source.ID, source.Revision)
	}
	for _, pool := range fleet.TargetPools {
		assert("target pool "+pool.ID, pool.Revision)
		for _, target := range pool.Targets {
			assert("target "+target.ID, target.Revision)
		}
	}
	for _, profile := range fleet.ProbeProfiles {
		assert("probe profile "+profile.ID, profile.Revision)
	}
	for _, policy := range fleet.RecoveryPolicies {
		assert("recovery policy "+policy.ID, policy.Revision)
	}
	for _, set := range fleet.DrillSets {
		assert("drill set "+set.ID, set.Revision)
	}
}

func openServiceStore(t *testing.T) *controllerstore.Store {
	t.Helper()
	store, err := controllerstore.Open(context.Background(), filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})
	return store
}

func reverseSources(values []planner.BackupSource) {
	for left, right := 0, len(values)-1; left < right; left, right = left+1, right-1 {
		values[left], values[right] = values[right], values[left]
	}
}

func reverseTargets(values []planner.RestoreTarget) {
	for left, right := 0, len(values)-1; left < right; left, right = left+1, right-1 {
		values[left], values[right] = values[right], values[left]
	}
}

func bytesContainRevision(payload json.RawMessage, revision string) bool {
	return strings.Contains(string(payload), revision)
}
