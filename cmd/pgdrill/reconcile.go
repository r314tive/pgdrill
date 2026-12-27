package main

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/r314tive/pgdrill/internal/application/publication"
	"github.com/r314tive/pgdrill/internal/checkpoint"
	"github.com/r314tive/pgdrill/internal/model"
)

func runAttemptReconcile(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("attempt reconcile", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var req publication.Request
	var confirm, format string
	fs.StringVar(&req.RunID, "run-id", "", "logical run id")
	fs.StringVar(&req.AttemptID, "attempt-id", "", "execution attempt id")
	fs.StringVar(&req.ReportPath, "report", "", "terminal report destination")
	fs.StringVar(&req.SpecDigest, "spec-digest", "", "spec digest (required without history)")
	fs.StringVar(&req.HistoryPath, "history-store", "", "existing history directory")
	fs.StringVar(&req.CheckpointPath, "checkpoint-dir", "", "journal directory, defaults to <report>.checkpoints")
	fs.StringVar(&confirm, "confirm", "", "apply the exact publication plan digest")
	fs.StringVar(&format, "format", "text", "text or json")
	if ok, code := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 || req.RunID == "" || req.AttemptID == "" || req.ReportPath == "" || (req.HistoryPath == "" && req.SpecDigest == "") || (req.SpecDigest != "" && !model.IsSHA256Digest(req.SpecDigest)) {
		fmt.Fprintln(stderr, "attempt reconcile requires -run-id, -attempt-id, -report and either -history-store or a valid -spec-digest")
		return 2
	}
	if confirm != "" && !model.IsSHA256Digest(confirm) {
		fmt.Fprintln(stderr, "invalid publication plan digest")
		return 2
	}
	if format != "text" && format != "json" {
		fmt.Fprintln(stderr, "expected text or json")
		return 2
	}
	if req.CheckpointPath == "" {
		req.CheckpointPath = checkpoint.PathForReport(req.ReportPath)
	}
	p, err := publication.Reconcile(ctx, req, confirm)
	if err != nil {
		fmt.Fprintf(stderr, "reconcile publication: %v\n", err)
		return 1
	}
	if format == "json" {
		err = writeIndentedJSON(stdout, p)
	} else {
		_, err = fmt.Fprintf(stdout, "Run: %s\nAttempt: %s\nJournal: %s\nStatus: %s\nRestore report: %t\nSuperseded by digest: %s\nAppend terminal event: %t\nSave history report: %t\nRepair history summary: %t\nFinish journal: %t\nPlan digest: %s\n", p.Identity.RunID, p.Identity.AttemptID, p.Phase, p.Status, p.RestoreReport, p.SupersededBy, p.AppendTerminal, p.SaveReport, p.RepairSummary, p.Finish, p.Digest)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
