package main

import (
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/r314tive/pgdrill/internal/adapters/barman"
)

const legacyBarmanHandoffSchemaVersion = "pgdrill.barman-legacy-handoff/v1"

type legacyBarmanHandoffOutput struct {
	SchemaVersion    string `json:"schema_version"`
	BeginWAL         string `json:"begin_wal"`
	WALArchivePrefix string `json:"wal_archive_prefix"`
	WALArchiveName   string `json:"wal_archive_name"`
	Scope            string `json:"scope"`
}

func runBarman(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printBarmanUsage(stderr)
		return 2
	}
	switch args[0] {
	case "legacy-handoff":
		return runBarmanLegacyHandoff(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		printBarmanUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown barman command %q\n\n", args[0])
		printBarmanUsage(stderr)
		return 2
	}
}

func runBarmanLegacyHandoff(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("barman legacy-handoff", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var recoveryInfoPath string
	var format string
	fs.StringVar(&recoveryInfoPath, "recovery-info", "", "path to Barman .barman-recover.info")
	fs.StringVar(&format, "format", "text", "output format: text or json")
	if ok, code := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "barman legacy-handoff does not accept positional arguments")
		return 2
	}
	if strings.TrimSpace(recoveryInfoPath) == "" {
		fmt.Fprintln(stderr, "barman legacy-handoff requires -recovery-info")
		return 2
	}
	format = strings.ToLower(strings.TrimSpace(format))
	if format != "text" && format != "json" {
		fmt.Fprintf(stderr, "unsupported format %q\n", format)
		return 2
	}

	info, err := barman.ReadLegacyRecoveryInfoFile(recoveryInfoPath)
	if err != nil {
		fmt.Fprintf(stderr, "read legacy Barman recovery info: %v\n", err)
		return 1
	}
	output := legacyBarmanHandoffOutput{
		SchemaVersion:    legacyBarmanHandoffSchemaVersion,
		BeginWAL:         info.BeginWAL,
		WALArchivePrefix: info.WALArchivePrefix,
		WALArchiveName:   info.WALArchiveName(),
		Scope:            "derived_metadata_only",
	}
	if format == "json" {
		if err := writeIndentedJSON(stdout, output); err != nil {
			fmt.Fprintf(stderr, "write legacy Barman handoff: %v\n", err)
			return 1
		}
		return 0
	}
	if err := writeLegacyBarmanHandoffText(stdout, output); err != nil {
		fmt.Fprintf(stderr, "write legacy Barman handoff: %v\n", err)
		return 1
	}
	return 0
}

func writeLegacyBarmanHandoffText(w io.Writer, output legacyBarmanHandoffOutput) error {
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	rows := [][2]string{
		{"Schema", output.SchemaVersion},
		{"Begin WAL", output.BeginWAL},
		{"WAL archive prefix", output.WALArchivePrefix},
		{"First ZIP archive", output.WALArchiveName},
		{"Scope", "Derived metadata only; archive availability and recovery are not verified."},
	}
	for _, row := range rows {
		if _, err := fmt.Fprintf(table, "%s:\t%s\n", row[0], row[1]); err != nil {
			return err
		}
	}
	return table.Flush()
}

func printBarmanUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  pgdrill barman <command> [flags]

Commands:
  legacy-handoff  Derive first ZIP-WAL archive identity from Barman 2.4 recovery metadata.
  help            Show this help.

The legacy handoff command is read-only. It does not run Barman, a recovery
script, SSH, unzip, PostgreSQL, or archive cleanup.

`)
}
