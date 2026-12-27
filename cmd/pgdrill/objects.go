package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/r314tive/pgdrill/internal/durablefs"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/objectproof"
	"github.com/r314tive/pgdrill/internal/report"
)

// digest comes from a selected candidate or an independently pinned read.
func objectReceipt(r model.DrillResult, digest string) ([]byte, error) {
	if r.Status != model.DrillStatusPassed || len(r.ObjectReads) == 0 {
		return nil, fmt.Errorf("versioned object proof requires a passed object drill")
	}
	b, err := objectproof.Receipt(r, digest)
	return append(b, '\n'), err
}

// The decision already contains every read. A receipt is a reproducible
// export of that decision, never a second authority on drill status.
func exportObjects(path string, c report.Candidate) error {
	r, err := c.Result()
	if err != nil {
		return err
	}
	data, err := objectReceipt(r, c.Identity().Digest)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".pgdrill-objects-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Link(f.Name(), path); err != nil {
		return err
	}
	return durablefs.SyncDirectory(dir)
}

func runReportObjects(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("report objects", flag.ContinueOnError)
	pin := reportDigestFlag(fs)
	fs.SetOutput(errOut)
	inv := evidenceFlag(fs, "inventory", "independent version inventory")
	receipt := evidenceFlag(fs, "receipt", "compare an existing object receipt")
	if ok, code := parseFlags(fs, args); !ok {
		return code
	}
	byReceipt := *receipt != "" && *pin == ""
	byDigest := *receipt == "" && model.IsSHA256Digest(*pin)
	if fs.NArg() != 1 || *inv == "" || !(byReceipt || byDigest) {
		fmt.Fprintln(errOut, "Usage: pgdrill report objects -inventory FILE (-receipt FILE | -report-digest SHA256) REPORT")
		return 2
	}
	var original []byte
	if byReceipt {
		var err error
		original, *pin, err = readObjectReference(*receipt)
		if err != nil {
			fmt.Fprintln(errOut, err)
			return 1
		}
	}
	r, err := report.ReadEvidenceFile(fs.Arg(0), *pin)
	if err == nil {
		err = objectproof.Match(r, *inv)
	}
	var data []byte
	if err == nil {
		data, err = objectReceipt(r, *pin)
	}
	if err == nil && byReceipt && !bytes.Equal(original, data) {
		err = fmt.Errorf("object receipt differs from verified report")
	}
	if err == nil {
		_, err = out.Write(data)
	}
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	return 0
}

// Only extract the decision pin here. The caller must compare the entire
// original receipt byte for byte before releasing any output.
func readObjectReference(path string) ([]byte, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	// The transfer array is bounded at 8 MiB. Allow room for the envelope.
	const max = 9 << 20
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, "", err
	}
	var ref struct {
		Digest string `json:"report_digest"`
	}
	if len(data) > max || json.Unmarshal(data, &ref) != nil || !model.IsSHA256Digest(ref.Digest) {
		return nil, "", fmt.Errorf("invalid object receipt")
	}
	return data, ref.Digest, nil
}
