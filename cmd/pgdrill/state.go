package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"sort"
	"text/tabwriter"
	"time"

	"github.com/r314tive/pgdrill/internal/application/stateinspect"
	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/executor"
)

func runState(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printStateUsage(stderr)
		return 2
	}
	switch args[0] {
	case "inspect":
		return runStateInspect(ctx, args[1:], stdout, stderr)
	case "help", "-h", "--help":
		printStateUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown state command %q\n\n", args[0])
		printStateUsage(stderr)
		return 2
	}
}

func runStateInspect(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("state inspect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var options stateinspect.Options
	var format string
	var timeout time.Duration
	fs.StringVar(&options.ControllerRoot, "controller", "", "existing offline controller state directory (absolute path)")
	fs.StringVar(&options.ExecutorRoot, "executor", "", "existing offline executor journal directory (absolute path)")
	fs.IntVar(&options.Acknowledgements.Limit, "limit", 100, "outstanding acknowledgement page size (1-1000)")
	fs.StringVar(&options.Acknowledgements.AfterClaimID, "after-claim", "", "exclusive claim ID cursor from the preceding page")
	fs.DurationVar(&timeout, "timeout", 30*time.Second, "total inspection deadline, including lock wait")
	fs.StringVar(&format, "format", "text", "output format: text or json")
	if ok, code := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "state inspect does not accept positional arguments")
		return 2
	}
	if format != "text" && format != "json" {
		fmt.Fprintln(stderr, "state inspect format must be text or json")
		return 2
	}
	if timeout <= 0 {
		fmt.Fprintln(stderr, "state inspect timeout must be positive")
		return 2
	}
	if options.ExecutorRoot == "" {
		paging := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "limit" || f.Name == "after-claim" {
				paging = true
			}
		})
		if paging {
			fmt.Fprintln(stderr, "state inspect paging requires -executor")
			return 2
		}
		options.Acknowledgements = executor.InspectionOptions{}
	}
	if err := options.Validate(); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	inspectionCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := stateinspect.Inspect(inspectionCtx, options)
	if err != nil {
		fmt.Fprintln(stderr, err)
		if ctx.Err() != nil {
			return exitCodeInterrupted
		}
		return 1
	}
	if format == "json" {
		err = writeIndentedJSON(stdout, result)
	} else {
		err = writeStateInspectionText(stdout, result)
	}
	if err != nil {
		fmt.Fprintf(stderr, "write state inspection: %v\n", err)
		return 1
	}
	return 0
}

func writeStateInspectionText(output io.Writer, report stateinspect.Report) error {
	var buffer bytes.Buffer
	w := tabwriter.NewWriter(&buffer, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "Verified offline metadata; not a recovery-readiness or process-liveness verdict.")
	fmt.Fprintln(w, "Each source is a separate snapshot. A digest identifies bytes, not authority.")
	if c := report.Controller; c != nil {
		fmt.Fprintf(w, "\nController\t%s\nState schema\t%d\nDatabase SHA256\t%s\n", c.DatabaseID, c.StateSchema, c.SourceSHA256)
		if c.AssignmentEpoch != "" {
			fmt.Fprintf(w, "Assignment epoch\t%s\n", c.AssignmentEpoch)
		}
		var states []string
		for state := range c.Attempts {
			states = append(states, string(state))
		}
		sort.Strings(states)
		for _, state := range states {
			fmt.Fprintf(w, "Attempts %s\t%d\n", state, c.Attempts[controllerstore.AttemptState(state)])
		}
		if gate := c.RestoreGate; gate != nil {
			status := "pending"
			if gate.CompletedAt != nil {
				status = "completed"
			}
			fmt.Fprintf(w, "Restore gate\t%s\nRestore ID\t%s\nRestore generation\t%d\nRestore source SHA256\t%s\n", status, gate.RestoreID, gate.Generation, gate.SourceSHA256)
			for _, requirement := range gate.Requirements {
				status = "pending"
				if requirement.CompletedAt != nil {
					status = "completed"
				}
				fmt.Fprintf(w, "Requirement %s\t%s\n", requirement.Requirement, status)
				if requirement.SubjectDigest != "" {
					fmt.Fprintf(w, "  Subject digest\t%s\n", requirement.SubjectDigest)
				}
				if requirement.EvidenceDigest != "" {
					fmt.Fprintf(w, "  Evidence digest\t%s\n", requirement.EvidenceDigest)
				}
			}
		}
	}
	if e := report.Executor; e != nil {
		fmt.Fprintf(w, "\nExecutor\t%s\nJournal\t%s\nState schema\t%d\nDatabase SHA256\t%s\nRetained assignments\t%d\nPending heartbeats\t%d\n", e.ExecutorID, e.JournalID, e.StateSchema, e.SourceSHA256, e.Assignments, e.PendingHeartbeats)
		if e.Startup != nil {
			fmt.Fprintf(w, "Stored startup phase\t%s\nStartup generation\t%d\n", e.Startup.Phase, e.Startup.Generation)
		}
		if c := e.Claims; c != nil {
			fmt.Fprintf(w, "Retained claims\t%d\n", c.Total)
			if c.PendingClaimID != "" {
				fmt.Fprintf(w, "Pending claim\t%s\n", c.PendingClaimID)
			}
			if c.StreamID != "" {
				fmt.Fprintf(w, "Claim stream\t%s\nLast sequence\t%d\nPreserved through\t%d\n", c.StreamID, *c.LastSequence, *c.PreservedThrough)
			}
		}
		if a := e.Acknowledgements; a != nil {
			fmt.Fprintf(w, "Acknowledgements total\t%d\nPending delivery\t%d\nPage items\t%d\n", a.Total, a.Pending, len(a.Items))
			if a.UnavailableAfterRestore != nil {
				fmt.Fprintf(w, "Unavailable after restore\t%d\n", *a.UnavailableAfterRestore)
			}
			for _, item := range a.Items {
				fmt.Fprintf(w, "\nClaim\t%s\nState\t%s\nController database\t%s\nOutcome epoch\t%s\nStream\t%s\nSequence\t%d\nAcknowledgement\t%s\nOutcome kind\t%s\nOutcome digest\t%s\n", item.ClaimID, item.State, item.DatabaseID, item.AssignmentEpoch, item.StreamID, item.ClaimSequence, item.AcknowledgementID, item.OutcomeKind, item.OutcomeDigest)
				if item.ReceiptID != "" {
					fmt.Fprintf(w, "Receipt\t%s\nReceipt controller epoch\t%s\n", item.ReceiptID, item.ReceiptControllerEpoch)
				}
			}
			if a.NextAfterClaimID != "" {
				fmt.Fprintf(w, "\nMore results; next -after-claim\t%s\n", a.NextAfterClaimID)
			}
		}
	}
	for _, attention := range report.Attention {
		fmt.Fprintf(w, "\nAttention %s\t%s (%d)\n", attention.Scope, attention.Code, attention.Count)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	_, err := output.Write(buffer.Bytes())
	return err
}

func printStateUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  pgdrill state <command> [flags]

Commands:
  inspect          Read verified offline controller and executor metadata.
  help             Show this help.

Inspect existing offline controller/executor metadata without changing state.
At least one directory is required. Stop its owner before inspection.
No PostgreSQL, provider, restore, reconciliation, or cleanup is performed.
Use pgdrill state inspect -h for flags.

`)
}
