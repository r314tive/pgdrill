package publication

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/history"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

// Upgrade after the old writer committed its decision, before it published
// either copy. Seed the original bytes directly: today's writer cannot stage them.
func TestReconcilePreservesDecidedHistoricalReport(t *testing.T) {
	for schema, path := range map[string]string{
		model.ReportSchemaV3: "../../../examples/pitr-report.json",
		model.ReportSchemaV5: "../../freshness/testdata/archived.json",
		model.ReportSchemaV4: "../../report/testdata/v4-backup-rpo.json",
	} {
		t.Run(schema, func(t *testing.T) { testReconcileHistoricalReport(t, schema, path, false) })
	}
}

func TestReconcileV2KeepsTypedDigestAndExistingProjection(t *testing.T) {
	testReconcileHistoricalReport(t, model.ReportSchemaV3, "../../../examples/pitr-report.json", true)
}

func testReconcileHistoricalReport(t *testing.T, schema, path string, legacyCursor bool) {
	ctx := t.Context()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := report.ReadJSON(bytes.NewReader(raw))
	if err != nil || r.SchemaVersion != schema {
		t.Fatalf("read historical fixture: %v", err)
	}
	root := t.TempDir()
	req := Request{
		RunID: r.ID, AttemptID: r.AttemptID, CheckpointPath: filepath.Join(root, "journal"),
		ReportPath: filepath.Join(root, "report.json"), HistoryPath: filepath.Join(root, "history"),
	}
	id := model.AttemptIdentity{RunID: r.ID, AttemptID: r.AttemptID, SpecDigest: r.SpecDigest}
	journal := checkpoint.DirectoryStore{Path: req.CheckpointPath}
	release, err := journal.AcquireAttempt(id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	digest := sha256.Sum256(raw)
	candidate, err := report.DecodeCandidate(raw, fmt.Sprintf("sha256:%x", digest))
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.StageReport(ctx, candidate); err == nil {
		t.Fatal("new staging accepted a historical report")
	}
	for _, op := range r.Operations {
		intent := op
		intent.State, intent.UpdatedAt = model.OperationStateIntent, op.StartedAt
		if err := journal.Save(ctx, intent); err != nil {
			t.Fatal(err)
		}
		if err := journal.Save(ctx, op); err != nil {
			t.Fatal(err)
		}
	}
	h := history.DirectoryStore{Path: req.HistoryPath}
	start := model.RunEvent{
		SchemaVersion: model.CurrentRunEventSchemaVersion, RunID: r.ID, AttemptID: r.AttemptID, SpecDigest: r.SpecDigest,
		Sequence: 1, Type: model.RunEventStarted, OccurredAt: r.StartedAt,
	}
	if err := h.WriteEvent(ctx, start); err != nil {
		t.Fatal(err)
	}
	prefix, err := model.ExtendEventDigest("", start)
	if err != nil {
		t.Fatal(err)
	}
	cursor := model.Execution{
		Schema: model.ExecutionSchema, Identity: id, Mode: r.Spec.Mode,
		Phase: model.ExecutionDecided, Stage: model.DrillStagePolicyEvaluation, Status: r.Status,
		Publication: model.Publication{
			ReportDigest: fmt.Sprintf("sha256:%x", digest), ReportSizeBytes: int64(len(raw)),
			PrefixDigest: prefix, TerminalSequence: 2, TerminalTime: r.FinishedAt.UTC().Format(time.RFC3339Nano),
		},
	}
	projection := raw
	if legacyCursor {
		// V2 had no staged file and pinned the typed document, allowing
		// a projection whose formatting differs from the history writer.
		cursor.Schema = model.ExecutionSchemaV2
		cursor.Phase = model.ExecutionReported
		cursor.ReportSizeBytes = 0
		cursor.ReportDigest, err = model.ReportDigest(r)
		if err != nil {
			t.Fatal(err)
		}
		projection, err = json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(req.ReportPath, projection, 0600); err != nil {
			t.Fatal(err)
		}
	}
	encoded, err := json.Marshal(cursor)
	if err != nil {
		t.Fatal(err)
	}
	key, err := json.Marshal(id)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(req.CheckpointPath, fmt.Sprintf("%x", sha256.Sum256(key)))
	if !legacyCursor {
		if err := os.Mkdir(base+".delivery", 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base+".delivery", fmt.Sprintf("%x.json", digest)), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(base+".owner", "execution.json"), encoded, 0600); err != nil {
		t.Fatal(err)
	}
	release()

	plan, err := Reconcile(ctx, req, "")
	if err != nil || plan.RestoreReport == legacyCursor || !plan.AppendTerminal || !plan.SaveReport || !plan.Finish {
		t.Fatalf("plan = %+v, err = %v", plan, err)
	}
	done, err := Reconcile(ctx, req, plan.Digest)
	if err != nil || done.Phase != model.ExecutionFinished || done.ReportDigest != cursor.ReportDigest {
		t.Fatalf("delivery = %+v, err = %v", done, err)
	}
	if got, err := os.ReadFile(req.ReportPath); err != nil || !bytes.Equal(got, projection) {
		t.Fatalf("public report bytes changed: %v", err)
	}
	stored, found, err := h.LoadReport(ctx, r.ID, r.AttemptID)
	if err != nil || !found || stored.SchemaVersion != schema {
		t.Fatalf("historical report: found=%v err=%v", found, err)
	}
}
