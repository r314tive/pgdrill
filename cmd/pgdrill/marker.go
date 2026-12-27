package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/r314tive/pgdrill/internal/freshness"
	"github.com/r314tive/pgdrill/internal/model"
)

func readMarker(path string) (freshness.Receipt, error) {
	f, err := os.Open(path)
	if err != nil {
		return freshness.Receipt{}, err
	}
	defer f.Close()
	const max = 4096
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return freshness.Receipt{}, err
	}
	if len(data) > max {
		return freshness.Receipt{}, fmt.Errorf("source receipt exceeds %d bytes", max)
	}
	return freshness.Parse(data)
}

func printMarkerUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  pgdrill marker probe -receipt FILE

Commands:
  probe            Print a YAML probe for an independent source receipt.
  help             Show this help.

`)
}

func runMarker(args []string, out, errOut io.Writer) int {
	if len(args) == 0 || args[0] != "probe" {
		if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
			printMarkerUsage(out)
			return 0
		}
		printMarkerUsage(errOut)
		return 2
	}
	fs := flag.NewFlagSet("marker probe", flag.ContinueOnError)
	fs.SetOutput(errOut)
	file := evidenceFlag(fs, "receipt", "independent source marker JSON file")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *file == "" || fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	r, err := readMarker(*file)
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	q, err := r.Query()
	if err == nil {
		_, err = fmt.Fprintf(out, "  - type: sql\n    name: %s\n    expect_true: true\n    query: %q\n", freshness.ProbeName, q)
	}
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	return 0
}

func runFreshness(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("report freshness", flag.ContinueOnError)
	pin := reportDigestFlag(fs)
	fs.SetOutput(errOut)
	file := evidenceFlag(fs, "receipt", "independent source marker JSON file")
	skewText := evidenceFlag(fs, "max-clock-skew", "upper bound on source and drill clock difference")
	limitText := evidenceFlag(fs, "max-age", "maximum marker age at drill start")
	fs.Usage = func() {
		fmt.Fprintln(errOut, "Usage: pgdrill report freshness -report-digest SHA256 -receipt FILE -max-age DURATION -max-clock-skew DURATION REPORT")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	limit, limitErr := time.ParseDuration(*limitText)
	skew, skewErr := time.ParseDuration(*skewText)
	if !model.IsSHA256Digest(*pin) || *file == "" || limitErr != nil || skewErr != nil || limit <= 0 || skew < 0 || fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	r, err := readMarker(*file)
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	proof, err := freshness.VerifyFile(r, limit, skew, fs.Arg(0), *pin)
	if err == nil {
		err = json.NewEncoder(out).Encode(proof)
	}
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	return 0
}
