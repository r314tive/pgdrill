package controllerstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestReplaceInventoryPublishesRevisionHeadsAndAudit(t *testing.T) {
	store := openInventoryTestStore(t)

	empty, err := store.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if empty.Generation != 0 || !empty.UpdatedAt.IsZero() || len(empty.Heads) != 0 {
		t.Fatalf("initial Inventory() = %+v, want empty generation", empty)
	}

	snapshot, err := store.replaceInventory(
		context.Background(),
		0,
		"operator-1",
		"initial inventory",
		[]InventoryResourceInput{
			{Kind: "target-pool", ID: "pool-a", Payload: json.RawMessage(`{"capacity": 2, "labels": {"zone": "a"}}`)},
			{Kind: "backup-source", ID: "source-a", Payload: json.RawMessage("{\n  \"driver\": \"wal-g\"\n}")},
		},
		func() time.Time { return testTime.Add(time.Minute) },
	)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Generation != 1 || !snapshot.UpdatedAt.Equal(testTime.Add(time.Minute)) {
		t.Fatalf("snapshot metadata = %+v", snapshot)
	}
	if len(snapshot.Heads) != 2 {
		t.Fatalf("heads = %d, want 2", len(snapshot.Heads))
	}
	if snapshot.Heads[0].Kind != "backup-source" || snapshot.Heads[1].Kind != "target-pool" {
		t.Fatalf("heads are not sorted: %+v", snapshot.Heads)
	}
	for _, head := range snapshot.Heads {
		if head.Deleted || head.PriorRevision != "" || !validInventoryRevision(head.Revision) {
			t.Errorf("invalid initial head: %+v", head)
		}
		if head.CreatedGeneration != 1 || head.HeadGeneration != 1 {
			t.Errorf("head generations = %d/%d, want 1/1", head.CreatedGeneration, head.HeadGeneration)
		}
		canonical, digest, err := canonicalInventoryPayload(head.Payload)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(canonical, head.Payload) || digest != head.PayloadSHA256 {
			t.Errorf("head payload is not canonical: %+v", head)
		}
	}

	events, err := store.InventoryAudit(context.Background(), 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("audit events = %d, want 1", len(events))
	}
	event := events[0]
	if event.Generation != 1 || event.ActorID != "operator-1" ||
		event.Reason != "initial inventory" ||
		!event.OccurredAt.Equal(testTime.Add(time.Minute)) ||
		len(event.Changes) == 0 || event.EventID == "" {
		t.Fatalf("audit event = %+v", event)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestReplaceInventoryIsIdempotentForEquivalentPayload(t *testing.T) {
	store := openInventoryTestStore(t)
	first := []InventoryResourceInput{{
		Kind:    "backup-source",
		ID:      "source-a",
		Payload: json.RawMessage(`{"driver":"wal-g","labels":{"b":"2","a":"1"}}`),
	}}
	snapshot, err := store.replaceInventory(
		context.Background(), 0, "operator-1", "create", first,
		func() time.Time { return testTime.Add(time.Minute) },
	)
	if err != nil {
		t.Fatal(err)
	}
	revision := snapshot.Heads[0].Revision

	second := []InventoryResourceInput{{
		Kind:    "backup-source",
		ID:      "source-a",
		Payload: json.RawMessage("{\n\"labels\": {\"a\":\"1\", \"b\":\"2\"}, \"driver\":\"wal-g\"}"),
	}}
	snapshot, err = store.replaceInventory(
		context.Background(), 1, "operator-2", "equivalent", second,
		func() time.Time { return testTime.Add(2 * time.Minute) },
	)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Generation != 1 || !snapshot.UpdatedAt.Equal(testTime.Add(time.Minute)) {
		t.Fatalf("no-op changed snapshot metadata: %+v", snapshot)
	}
	if snapshot.Heads[0].Revision != revision {
		t.Fatalf("no-op revision = %q, want %q", snapshot.Heads[0].Revision, revision)
	}
	events, err := store.InventoryAudit(context.Background(), 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("no-op created audit event: %d", len(events))
	}
}

func TestReplaceInventoryUpdatesDeletesAndResurrects(t *testing.T) {
	store := openInventoryTestStore(t)
	initial, err := store.replaceInventory(
		context.Background(), 0, "operator-1", "initial",
		[]InventoryResourceInput{
			{Kind: "backup-source", ID: "source-a", Payload: json.RawMessage(`{"value":1}`)},
			{Kind: "backup-source", ID: "source-b", Payload: json.RawMessage(`{"value":2}`)},
		},
		func() time.Time { return testTime.Add(time.Minute) },
	)
	if err != nil {
		t.Fatal(err)
	}
	initialByKey := inventoryHeadsByKey(initial.Heads)

	changed, err := store.replaceInventory(
		context.Background(), 1, "operator-2", "replace",
		[]InventoryResourceInput{
			{Kind: "backup-source", ID: "source-a", Payload: json.RawMessage(`{"value":3}`)},
			{Kind: "target-pool", ID: "pool-a", Payload: json.RawMessage(`{"capacity":1}`)},
		},
		func() time.Time { return testTime.Add(2 * time.Minute) },
	)
	if err != nil {
		t.Fatal(err)
	}
	if changed.Generation != 2 || len(changed.Heads) != 3 {
		t.Fatalf("changed snapshot = %+v", changed)
	}
	changedByKey := inventoryHeadsByKey(changed.Heads)
	updated := changedByKey[inventoryKey("backup-source", "source-a")]
	if updated.PriorRevision != initialByKey[inventoryKey("backup-source", "source-a")].Revision || updated.Deleted {
		t.Fatalf("updated source = %+v", updated)
	}
	deleted := changedByKey[inventoryKey("backup-source", "source-b")]
	if !deleted.Deleted || deleted.PriorRevision != initialByKey[inventoryKey("backup-source", "source-b")].Revision || len(deleted.Payload) != 0 {
		t.Fatalf("deleted source = %+v", deleted)
	}

	resurrected, err := store.replaceInventory(
		context.Background(), 2, "operator-3", "resurrect",
		[]InventoryResourceInput{
			{Kind: "backup-source", ID: "source-a", Payload: json.RawMessage(`{"value":3}`)},
			{Kind: "backup-source", ID: "source-b", Payload: json.RawMessage(`{"value":2}`)},
			{Kind: "target-pool", ID: "pool-a", Payload: json.RawMessage(`{"capacity":1}`)},
		},
		func() time.Time { return testTime.Add(3 * time.Minute) },
	)
	if err != nil {
		t.Fatal(err)
	}
	resurrectedHead := inventoryHeadsByKey(resurrected.Heads)[inventoryKey("backup-source", "source-b")]
	if resurrectedHead.Deleted || resurrectedHead.PriorRevision != deleted.Revision ||
		resurrectedHead.Revision == initialByKey[inventoryKey("backup-source", "source-b")].Revision {
		t.Fatalf("resurrected source = %+v", resurrectedHead)
	}
	if err := store.Verify(context.Background()); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestReplaceInventoryRejectsGenerationConflictWithoutMutation(t *testing.T) {
	store := openInventoryTestStore(t)
	input := []InventoryResourceInput{{Kind: "backup-source", ID: "source-a", Payload: json.RawMessage(`{"value":1}`)}}
	if _, err := store.ReplaceInventory(context.Background(), 0, "operator-1", "create", input); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReplaceInventory(context.Background(), 0, "operator-2", "stale", input); !errors.Is(err, ErrInventoryConflict) {
		t.Fatalf("ReplaceInventory() error = %v, want ErrInventoryConflict", err)
	}
	snapshot, err := store.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Generation != 1 || len(snapshot.Heads) != 1 {
		t.Fatalf("inventory mutated after conflict: %+v", snapshot)
	}
}

func TestReplaceInventoryRejectsClockRollback(t *testing.T) {
	store := openInventoryTestStore(t)
	if _, err := store.replaceInventory(
		context.Background(),
		0,
		"operator-1",
		"before database",
		[]InventoryResourceInput{{Kind: "backup-source", ID: "source-a", Payload: json.RawMessage(`{"value":1}`)}},
		func() time.Time { return testTime.Add(-time.Second) },
	); err == nil || !strings.Contains(err.Error(), "precedes database creation") {
		t.Fatalf("ReplaceInventory() error = %v, want database creation clock rejection", err)
	}
	if _, err := store.replaceInventory(
		context.Background(),
		0,
		"operator-1",
		"initial",
		[]InventoryResourceInput{{Kind: "backup-source", ID: "source-a", Payload: json.RawMessage(`{"value":1}`)}},
		func() time.Time { return testTime.Add(time.Minute) },
	); err != nil {
		t.Fatal(err)
	}
	if _, err := store.replaceInventory(
		context.Background(),
		1,
		"operator-2",
		"clock rollback",
		[]InventoryResourceInput{{Kind: "backup-source", ID: "source-a", Payload: json.RawMessage(`{"value":2}`)}},
		func() time.Time { return testTime },
	); err == nil || !strings.Contains(err.Error(), "precedes") {
		t.Fatalf("ReplaceInventory() error = %v, want clock rollback rejection", err)
	}
	snapshot, err := store.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Generation != 1 {
		t.Fatalf("clock rollback mutated generation to %d", snapshot.Generation)
	}
}

func TestReplaceInventorySerializesConcurrentGenerationCAS(t *testing.T) {
	store := openInventoryTestStore(t)
	start := make(chan struct{})
	errorsByCall := make(chan error, 2)
	var wait sync.WaitGroup
	for index := 0; index < 2; index++ {
		index := index
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			_, err := store.ReplaceInventory(
				context.Background(),
				0,
				fmt.Sprintf("operator-%d", index+1),
				"concurrent",
				[]InventoryResourceInput{{
					Kind:    "backup-source",
					ID:      fmt.Sprintf("source-%d", index+1),
					Payload: json.RawMessage(`{"value":1}`),
				}},
			)
			errorsByCall <- err
		}()
	}
	close(start)
	wait.Wait()
	close(errorsByCall)

	successes := 0
	conflicts := 0
	for err := range errorsByCall {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrInventoryConflict):
			conflicts++
		default:
			t.Fatalf("concurrent ReplaceInventory() error = %v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("successes/conflicts = %d/%d, want 1/1", successes, conflicts)
	}
}

func TestReplaceInventorySurvivesProcessLossAtCommitBoundary(t *testing.T) {
	if os.Getenv("PGDRILL_INVENTORY_COMMIT_HELPER") == "1" {
		root := os.Getenv("PGDRILL_INVENTORY_COMMIT_ROOT")
		stage := os.Getenv("PGDRILL_INVENTORY_COMMIT_STAGE")
		store, err := Open(context.Background(), root)
		if err != nil {
			os.Exit(84)
		}
		_, _ = store.replaceInventoryWithOptions(
			context.Background(),
			0,
			"operator-1",
			"process loss",
			[]InventoryResourceInput{{
				Kind:    "backup-source",
				ID:      "source-a",
				Payload: json.RawMessage(`{"value":1}`),
			}},
			inventoryOptions{
				now: func() time.Time { return time.Now().Add(time.Minute) },
				fault: func(observed string) {
					if observed != stage {
						return
					}
					if stage == "before-commit" {
						os.Exit(82)
					}
					os.Exit(83)
				},
			},
		)
		os.Exit(85)
	}

	for _, test := range []struct {
		stage          string
		exitCode       int
		wantGeneration int64
	}{
		{stage: "before-commit", exitCode: 82, wantGeneration: 0},
		{stage: "after-commit", exitCode: 83, wantGeneration: 1},
	} {
		t.Run(test.stage, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "state")
			store, err := Open(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}

			command := exec.Command(os.Args[0], "-test.run=^TestReplaceInventorySurvivesProcessLossAtCommitBoundary$")
			command.Env = append(os.Environ(),
				"PGDRILL_INVENTORY_COMMIT_HELPER=1",
				"PGDRILL_INVENTORY_COMMIT_ROOT="+root,
				"PGDRILL_INVENTORY_COMMIT_STAGE="+test.stage,
			)
			err = command.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != test.exitCode {
				t.Fatalf("helper error = %v, want exit %d", err, test.exitCode)
			}

			reopened, err := Open(context.Background(), root)
			if err != nil {
				t.Fatalf("Open() after process loss error = %v", err)
			}
			defer reopened.Close() //nolint:errcheck
			snapshot, err := reopened.Inventory(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if snapshot.Generation != test.wantGeneration {
				t.Fatalf("generation = %d, want %d", snapshot.Generation, test.wantGeneration)
			}
			if test.wantGeneration == 0 && len(snapshot.Heads) != 0 {
				t.Fatalf("pre-commit process loss published heads: %+v", snapshot.Heads)
			}
			if test.wantGeneration == 1 && len(snapshot.Heads) != 1 {
				t.Fatalf("post-commit process loss lost committed head: %+v", snapshot.Heads)
			}
			if err := reopened.Verify(context.Background()); err != nil {
				t.Fatalf("Verify() after process loss error = %v", err)
			}
		})
	}
}

func TestReplaceInventoryRejectsInvalidInputs(t *testing.T) {
	store := openInventoryTestStore(t)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	large := `{"value":"` + strings.Repeat("x", maxInventoryPayloadBytes) + `"}`

	tests := []struct {
		name       string
		ctx        context.Context
		expected   int64
		actor      string
		reason     string
		resources  []InventoryResourceInput
		want       string
		nilContext bool
	}{
		{name: "nil context", actor: "operator-1", want: "context is required", nilContext: true},
		{name: "canceled context", ctx: canceled, actor: "operator-1", want: context.Canceled.Error()},
		{name: "negative generation", ctx: context.Background(), expected: -1, actor: "operator-1", want: "must not be negative"},
		{name: "invalid actor", ctx: context.Background(), actor: "operator name", want: "actor_id"},
		{name: "control in reason", ctx: context.Background(), actor: "operator-1", reason: "bad\nreason", want: "control"},
		{name: "invalid kind", ctx: context.Background(), actor: "operator-1", resources: []InventoryResourceInput{{Kind: "Backup", ID: "a", Payload: json.RawMessage(`{}`)}}, want: "invalid kind"},
		{name: "invalid id", ctx: context.Background(), actor: "operator-1", resources: []InventoryResourceInput{{Kind: "backup-source", ID: "bad id", Payload: json.RawMessage(`{}`)}}, want: "is invalid"},
		{name: "missing payload", ctx: context.Background(), actor: "operator-1", resources: []InventoryResourceInput{{Kind: "backup-source", ID: "a"}}, want: "payload is required"},
		{name: "scalar payload", ctx: context.Background(), actor: "operator-1", resources: []InventoryResourceInput{{Kind: "backup-source", ID: "a", Payload: json.RawMessage(`1`)}}, want: "JSON object"},
		{name: "duplicate field", ctx: context.Background(), actor: "operator-1", resources: []InventoryResourceInput{{Kind: "backup-source", ID: "a", Payload: json.RawMessage(`{"x":1,"x":2}`)}}, want: "duplicate JSON"},
		{name: "oversized payload", ctx: context.Background(), actor: "operator-1", resources: []InventoryResourceInput{{Kind: "backup-source", ID: "a", Payload: json.RawMessage(large)}}, want: "payload exceeds"},
		{name: "duplicate resource", ctx: context.Background(), actor: "operator-1", resources: []InventoryResourceInput{{Kind: "backup-source", ID: "a", Payload: json.RawMessage(`{}`)}, {Kind: "backup-source", ID: "a", Payload: json.RawMessage(`{}`)}}, want: "duplicate inventory resource"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := test.ctx
			if test.nilContext {
				ctx = nil
			}
			_, err := store.ReplaceInventory(ctx, test.expected, test.actor, test.reason, test.resources)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ReplaceInventory() error = %v, want %q", err, test.want)
			}
		})
	}
	snapshot, err := store.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Generation != 0 {
		t.Fatalf("invalid requests mutated generation to %d", snapshot.Generation)
	}
}

func TestReplaceInventoryRejectsAggregatePayloadLimit(t *testing.T) {
	store := openInventoryTestStore(t)
	value := strings.Repeat("x", 900<<10)
	resources := make([]InventoryResourceInput, 5)
	for index := range resources {
		resources[index] = InventoryResourceInput{
			Kind:    "backup-source",
			ID:      fmt.Sprintf("source-%d", index),
			Payload: json.RawMessage(`{"value":"` + value + `"}`),
		}
	}
	if _, err := store.ReplaceInventory(
		context.Background(), 0, "operator-1", "oversized", resources,
	); err == nil || !strings.Contains(err.Error(), "payloads exceed") {
		t.Fatalf("ReplaceInventory() error = %v, want aggregate limit", err)
	}
	snapshot, err := store.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Generation != 0 {
		t.Fatalf("aggregate limit failure mutated generation to %d", snapshot.Generation)
	}
}

func TestInventoryIdentityLimitCountsRetainedTombstones(t *testing.T) {
	current := map[string]InventoryHead{
		inventoryKey("backup-source", "active"): {
			Kind: "backup-source",
			ID:   "active",
		},
		inventoryKey("backup-source", "deleted"): {
			Kind:    "backup-source",
			ID:      "deleted",
			Deleted: true,
		},
	}
	desired := map[string]canonicalInventoryInput{
		inventoryKey("backup-source", "active"): {
			kind: "backup-source",
			id:   "active",
		},
		inventoryKey("backup-source", "new"): {
			kind: "backup-source",
			id:   "new",
		},
	}
	if err := requireInventoryIdentityLimit(current, desired, 2); err == nil ||
		!strings.Contains(err.Error(), "retained resource identities") {
		t.Fatalf("requireInventoryIdentityLimit() error = %v, want retained identity limit", err)
	}
}

func TestInventoryDetectsPayloadAndAuditCorruption(t *testing.T) {
	t.Run("payload", func(t *testing.T) {
		store := openInventoryTestStore(t)
		seedInventory(t, store)
		if _, err := store.database.Exec(`
UPDATE controller_inventory_revisions
SET payload = x'7b7d'
WHERE deleted = 0
`); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Inventory(context.Background()); !errors.Is(err, ErrInventoryCorrupt) {
			t.Fatalf("Inventory() error = %v, want ErrInventoryCorrupt", err)
		}
	})

	t.Run("audit", func(t *testing.T) {
		store := openInventoryTestStore(t)
		seedInventory(t, store)
		if _, err := store.database.Exec(`
UPDATE controller_inventory_audit
SET changes_sha256 = ?
WHERE generation = 1
`, strings.Repeat("0", 64)); err != nil {
			t.Fatal(err)
		}
		if _, err := store.InventoryAudit(context.Background(), 0, 10); !errors.Is(err, ErrInventoryCorrupt) {
			t.Fatalf("InventoryAudit() error = %v, want ErrInventoryCorrupt", err)
		}
		if err := store.Verify(context.Background()); !errors.Is(err, ErrInventoryCorrupt) {
			t.Fatalf("Verify() error = %v, want ErrInventoryCorrupt", err)
		}
	})

	t.Run("generation gap", func(t *testing.T) {
		store := openInventoryTestStore(t)
		seedInventory(t, store)
		if _, err := store.database.Exec(`
UPDATE controller_inventory_state
SET generation = 2, updated_at = '2026-08-26T09:12:11.123456789Z'
WHERE singleton = 1
`); err != nil {
			t.Fatal(err)
		}
		if err := store.Verify(context.Background()); !errors.Is(err, ErrInventoryCorrupt) {
			t.Fatalf("Verify() error = %v, want ErrInventoryCorrupt", err)
		}
	})

	t.Run("stale head", func(t *testing.T) {
		store := openInventoryTestStore(t)
		first, err := store.replaceInventory(
			context.Background(),
			0,
			"operator-1",
			"first",
			[]InventoryResourceInput{{Kind: "backup-source", ID: "source-a", Payload: json.RawMessage(`{"value":1}`)}},
			func() time.Time { return testTime.Add(time.Minute) },
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.replaceInventory(
			context.Background(),
			1,
			"operator-1",
			"second",
			[]InventoryResourceInput{{Kind: "backup-source", ID: "source-a", Payload: json.RawMessage(`{"value":2}`)}},
			func() time.Time { return testTime.Add(2 * time.Minute) },
		); err != nil {
			t.Fatal(err)
		}
		if _, err := store.database.Exec(`
UPDATE controller_inventory_heads
SET revision = ?, generation = 1
WHERE kind = 'backup-source' AND resource_id = 'source-a'
`, first.Heads[0].Revision); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Inventory(context.Background()); !errors.Is(err, ErrInventoryCorrupt) {
			t.Fatalf("Inventory() error = %v, want ErrInventoryCorrupt", err)
		}
		if err := store.Verify(context.Background()); !errors.Is(err, ErrInventoryCorrupt) {
			t.Fatalf("Verify() error = %v, want ErrInventoryCorrupt", err)
		}
	})

	t.Run("revision time", func(t *testing.T) {
		store := openInventoryTestStore(t)
		seedInventory(t, store)
		if _, err := store.database.Exec(`
UPDATE controller_inventory_revisions
SET created_at = ?
WHERE created_generation = 1
`, testTime.Add(2*time.Minute).Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
		if err := store.Verify(context.Background()); !errors.Is(err, ErrInventoryCorrupt) {
			t.Fatalf("Verify() error = %v, want ErrInventoryCorrupt", err)
		}
	})

	t.Run("branched revision chain", func(t *testing.T) {
		store := openInventoryTestStore(t)
		var snapshots []InventorySnapshot
		for generation := int64(0); generation < 3; generation++ {
			snapshot, err := store.replaceInventory(
				context.Background(),
				generation,
				"operator-1",
				fmt.Sprintf("generation %d", generation+1),
				[]InventoryResourceInput{{
					Kind:    "backup-source",
					ID:      "source-a",
					Payload: json.RawMessage(fmt.Sprintf(`{"value":%d}`, generation+1)),
				}},
				func() time.Time { return testTime.Add(time.Duration(generation+1) * time.Minute) },
			)
			if err != nil {
				t.Fatal(err)
			}
			snapshots = append(snapshots, snapshot)
		}
		rewriteLatestInventoryRevisionAsBranch(t, store, snapshots[0].Heads[0].Revision, snapshots[2].Heads[0])
		if err := store.Verify(context.Background()); !errors.Is(err, ErrInventoryCorrupt) {
			t.Fatalf("Verify() error = %v, want ErrInventoryCorrupt", err)
		}
	})
}

func TestInventoryAuditIsBoundedAndPaginates(t *testing.T) {
	store := openInventoryTestStore(t)
	for generation := int64(0); generation < 3; generation++ {
		_, err := store.replaceInventory(
			context.Background(),
			generation,
			"operator-1",
			fmt.Sprintf("generation %d", generation+1),
			[]InventoryResourceInput{{
				Kind:    "backup-source",
				ID:      "source-a",
				Payload: json.RawMessage(fmt.Sprintf(`{"value":%d}`, generation+1)),
			}},
			func() time.Time { return testTime.Add(time.Duration(generation+1) * time.Minute) },
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	events, err := store.InventoryAudit(context.Background(), 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Generation != 2 {
		t.Fatalf("InventoryAudit() = %+v, want generation 2", events)
	}
	if _, err := store.InventoryAudit(context.Background(), -1, 1); err == nil {
		t.Fatal("InventoryAudit() accepted negative generation")
	}
	if _, err := store.InventoryAudit(context.Background(), 0, 0); err == nil {
		t.Fatal("InventoryAudit() accepted zero limit")
	}
	if _, err := store.InventoryAudit(context.Background(), 0, maxInventoryAuditLimit+1); err == nil {
		t.Fatal("InventoryAudit() accepted excessive limit")
	}
	//lint:ignore SA1012 exercising the explicit nil-context contract
	if _, err := store.InventoryAudit(nil, 0, 1); err == nil {
		t.Fatal("InventoryAudit(nil) succeeded")
	}
}

func TestInventoryOperationsRejectClosedStore(t *testing.T) {
	store := openInventoryTestStore(t)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Inventory(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("Inventory() error = %v, want ErrClosed", err)
	}
	if _, err := store.ReplaceInventory(context.Background(), 0, "operator-1", "", nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("ReplaceInventory() error = %v, want ErrClosed", err)
	}
	if _, err := store.InventoryAudit(context.Background(), 0, 1); !errors.Is(err, ErrClosed) {
		t.Fatalf("InventoryAudit() error = %v, want ErrClosed", err)
	}
}

func openInventoryTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := open(context.Background(), filepath.Join(t.TempDir(), "state"), deterministicOptions())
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

func seedInventory(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.replaceInventory(
		context.Background(),
		0,
		"operator-1",
		"seed",
		[]InventoryResourceInput{{Kind: "backup-source", ID: "source-a", Payload: json.RawMessage(`{"value":1}`)}},
		func() time.Time { return testTime.Add(time.Minute) },
	); err != nil {
		t.Fatal(err)
	}
}

func inventoryHeadsByKey(heads []InventoryHead) map[string]InventoryHead {
	result := make(map[string]InventoryHead, len(heads))
	for _, head := range heads {
		result[inventoryKey(head.Kind, head.ID)] = head
	}
	return result
}

func rewriteLatestInventoryRevisionAsBranch(
	t *testing.T,
	store *Store,
	branchPrior string,
	latest InventoryHead,
) {
	t.Helper()
	branchRevision, err := inventoryRevision(latest.Kind, latest.ID, branchPrior, latest.Deleted, latest.Payload)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := json.Marshal([]inventoryAuditChange{{
		Kind:           latest.Kind,
		ID:             latest.ID,
		BeforeRevision: branchPrior,
		AfterRevision:  branchRevision,
		Deleted:        latest.Deleted,
	}})
	if err != nil {
		t.Fatal(err)
	}
	changesDigest := sha256Hex(changes)
	var databaseID string
	if err := store.database.QueryRow(`
SELECT database_id FROM controller_metadata WHERE singleton = 1
`).Scan(&databaseID); err != nil {
		t.Fatal(err)
	}
	eventPayload, err := json.Marshal(inventoryEventEnvelope{
		DatabaseID:    databaseID,
		Generation:    latest.CreatedGeneration,
		ActorID:       "operator-1",
		Reason:        fmt.Sprintf("generation %d", latest.CreatedGeneration),
		OccurredAt:    latest.CreatedAt.Format(time.RFC3339Nano),
		ChangesSHA256: changesDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := store.database.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.Exec(`
DELETE FROM controller_inventory_heads
WHERE kind = ? AND resource_id = ?
`, latest.Kind, latest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`
UPDATE controller_inventory_revisions
SET revision = ?, prior_revision = ?
WHERE kind = ? AND resource_id = ? AND revision = ?
`, branchRevision, branchPrior, latest.Kind, latest.ID, latest.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`
UPDATE controller_inventory_audit
SET event_id = ?, changes = ?, changes_sha256 = ?
WHERE generation = ?
`, sha256Hex(eventPayload), changes, changesDigest, latest.CreatedGeneration); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`
INSERT INTO controller_inventory_heads (kind, resource_id, revision, generation)
VALUES (?, ?, ?, ?)
`, latest.Kind, latest.ID, branchRevision, latest.CreatedGeneration); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
