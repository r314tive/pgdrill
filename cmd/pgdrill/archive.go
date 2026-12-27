package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/r314tive/pgdrill/internal/archivetree"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

const archiveUsage = `Usage:
  pgdrill archive digest -source DIR
  pgdrill archive snapshot -source DIR -destination DIR -digest SHA256 -max-bytes N
  pgdrill report archive -report-digest SHA256 -digest SHA256 REPORT

Commands:
  digest           Hash an offline FILE archive.
  snapshot         Copy a bounded archive and verify its digest.
  help             Show this help.

`

func printArchiveUsage(w io.Writer) { fmt.Fprint(w, archiveUsage) }

func runArchive(ctx context.Context, args []string, out, errOut io.Writer) int {
	if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		printArchiveUsage(out)
		return 0
	}
	if len(args) == 0 || (args[0] != "digest" && args[0] != "snapshot") {
		printArchiveUsage(errOut)
		return 2
	}
	snapshot := args[0] == "snapshot"
	fs := flag.NewFlagSet("archive "+args[0], flag.ContinueOnError)
	fs.SetOutput(errOut)
	source := fs.String("source", "", "quiescent FILE archive")
	var dest, digest string
	var expected *string
	var limit int64
	if snapshot {
		fs.StringVar(&dest, "destination", "", "new private directory")
		expected = evidenceFlag(fs, "digest", "trusted expected archive digest")
		fs.Int64Var(&limit, "max-bytes", 0, "maximum total file payload")
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if snapshot {
		digest = *expected
	}
	if *source == "" || fs.NArg() != 0 || snapshot && (dest == "" || !archivetree.Valid(digest) || limit <= 0) {
		printArchiveUsage(errOut)
		return 2
	}
	var err error
	if snapshot {
		err = archivetree.Snapshot(ctx, *source, dest, digest, limit)
	} else {
		digest, err = archivetree.Digest(ctx, *source)
	}
	if err == nil {
		_, err = fmt.Fprintln(out, digest)
	}
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	return 0
}

func runReportArchive(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("report archive", flag.ContinueOnError)
	pin := reportDigestFlag(fs)
	fs.SetOutput(errOut)
	expected := evidenceFlag(fs, "digest", "independently retained archive digest")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 1 || !archivetree.Valid(*expected) || !model.IsSHA256Digest(*pin) {
		printArchiveUsage(errOut)
		return 2
	}
	r, err := report.ReadEvidenceFile(fs.Arg(0), *pin)
	if err == nil && (r.SchemaVersion != model.CurrentReportSchemaVersion || r.Status != model.DrillStatusPassed || r.Spec == nil || r.Spec.Source.ArchiveContentDigest != *expected) {
		err = fmt.Errorf("expected a passed WAL-G report with matching archive content evidence")
	}
	if err == nil {
		_, err = fmt.Fprintln(out, *expected)
	}
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	return 0
}
