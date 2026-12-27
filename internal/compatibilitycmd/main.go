package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/r314tive/pgdrill/internal/compatibility"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("compatibility-summary", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var candidateCommit, candidateVersion, format, matrixPath, readmePath, repositoryRoot string
	var write bool
	fs.StringVar(&candidateCommit, "candidate-commit", "", "exact candidate commit to audit")
	fs.StringVar(&candidateVersion, "candidate-version", "", "exact candidate version to audit")
	fs.StringVar(&format, "format", "text", "candidate audit format: text or json")
	fs.StringVar(&matrixPath, "matrix", "compatibility/matrix.yaml", "compatibility matrix path")
	fs.StringVar(&readmePath, "readme", "README.md", "README path")
	fs.StringVar(&repositoryRoot, "repository-root", ".", "repository root for candidate evidence validation")
	fs.BoolVar(&write, "write", false, "update the README summary in place")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "compatibility-summary does not accept positional arguments")
		return 2
	}

	matrixPayload, err := compatibility.ReadMatrixFile(matrixPath)
	if err != nil {
		fmt.Fprintf(stderr, "read compatibility matrix: %v\n", err)
		return 1
	}
	matrix, err := compatibility.Parse(matrixPayload)
	if err != nil {
		fmt.Fprintf(stderr, "parse compatibility matrix: %v\n", err)
		return 1
	}
	if candidateCommit != "" || candidateVersion != "" {
		if candidateCommit == "" || candidateVersion == "" {
			fmt.Fprintln(stderr, "candidate audit requires both -candidate-commit and -candidate-version")
			return 2
		}
		if write {
			fmt.Fprintln(stderr, "candidate audit cannot be combined with -write")
			return 2
		}
		if format != "text" && format != "json" {
			fmt.Fprintln(stderr, "candidate audit -format must be text or json")
			return 2
		}
		if err := matrix.ValidateReferences(repositoryRoot); err != nil {
			fmt.Fprintf(stderr, "validate compatibility evidence: %v\n", err)
			return 1
		}
		audit, err := matrix.AuditCandidate(candidateCommit, candidateVersion)
		if err != nil {
			fmt.Fprintf(stderr, "audit candidate: %v\n", err)
			return 1
		}
		if format == "json" {
			encoder := json.NewEncoder(stdout)
			encoder.SetIndent("", "  ")
			if err := encoder.Encode(audit); err != nil {
				fmt.Fprintf(stderr, "encode candidate audit: %v\n", err)
				return 1
			}
			return 0
		}
		fmt.Fprint(stdout, compatibility.RenderCandidateAuditText(audit))
		return 0
	}
	if format != "text" {
		fmt.Fprintln(stderr, "-format is available only with candidate audit")
		return 2
	}
	rendered, err := compatibility.RenderFieldSummaryMarkdown(matrix)
	if err != nil {
		fmt.Fprintf(stderr, "render compatibility summary: %v\n", err)
		return 1
	}

	readmePayload, err := os.ReadFile(readmePath)
	if err != nil {
		fmt.Fprintf(stderr, "read README: %v\n", err)
		return 1
	}
	updated, err := compatibility.ReplaceFieldSummaryMarkdown(string(readmePayload), rendered)
	if err != nil {
		fmt.Fprintf(stderr, "replace README compatibility summary: %v\n", err)
		return 1
	}
	if updated == string(readmePayload) {
		fmt.Fprintln(stdout, "compatibility summary is current")
		return 0
	}
	if !write {
		fmt.Fprintln(stderr, "README compatibility summary is stale; run make compatibility-summary")
		return 1
	}
	info, err := os.Stat(readmePath)
	if err != nil {
		fmt.Fprintf(stderr, "stat README: %v\n", err)
		return 1
	}
	if err := os.WriteFile(readmePath, []byte(updated), info.Mode().Perm()); err != nil {
		fmt.Fprintf(stderr, "write README: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "updated compatibility summary")
	return 0
}
