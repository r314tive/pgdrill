package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/tools/cover"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("covermerge", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var inputPath, outputPath string
	fs.StringVar(&inputPath, "input", "", "raw Go coverage profile")
	fs.StringVar(&outputPath, "output", "", "canonical Go coverage profile")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "covermerge does not accept positional arguments")
		return 2
	}
	if inputPath == "" || outputPath == "" {
		fmt.Fprintln(stderr, "covermerge requires both -input and -output")
		return 2
	}

	payload, err := os.ReadFile(inputPath)
	if err != nil {
		fmt.Fprintf(stderr, "read coverage profile: %v\n", err)
		return 1
	}
	canonical, blocks, err := canonicalProfile(payload)
	if err != nil {
		fmt.Fprintf(stderr, "canonicalize coverage profile: %v\n", err)
		return 1
	}
	if err := writeFileAtomically(outputPath, canonical); err != nil {
		fmt.Fprintf(stderr, "write canonical coverage profile: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "canonicalized %d coverage blocks\n", blocks)
	return 0
}

func canonicalProfile(payload []byte) ([]byte, int, error) {
	mode, err := coverageMode(payload)
	if err != nil {
		return nil, 0, err
	}
	profiles, err := cover.ParseProfilesFromReader(bytes.NewReader(payload))
	if err != nil {
		return nil, 0, err
	}

	var rendered strings.Builder
	rendered.WriteString("mode: ")
	rendered.WriteString(mode)
	rendered.WriteByte('\n')
	blocks := 0
	for _, profile := range profiles {
		if profile.Mode != mode {
			return nil, 0, fmt.Errorf("profile %q has mode %q, expected %q", profile.FileName, profile.Mode, mode)
		}
		for _, block := range profile.Blocks {
			fmt.Fprintf(
				&rendered,
				"%s:%d.%d,%d.%d %d %d\n",
				profile.FileName,
				block.StartLine,
				block.StartCol,
				block.EndLine,
				block.EndCol,
				block.NumStmt,
				block.Count,
			)
			blocks++
		}
	}
	return []byte(rendered.String()), blocks, nil
}

func coverageMode(payload []byte) (string, error) {
	line, _, _ := bytes.Cut(payload, []byte("\n"))
	const prefix = "mode: "
	mode := strings.TrimPrefix(string(line), prefix)
	if mode == "" || mode == string(line) {
		return "", fmt.Errorf("invalid coverage profile header %q", line)
	}
	switch mode {
	case "set", "count", "atomic":
		return mode, nil
	default:
		return "", fmt.Errorf("unsupported coverage profile mode %q", mode)
	}
}

func writeFileAtomically(path string, payload []byte) (err error) {
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, ".pgdrill-covermerge-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	closed := false
	defer func() {
		if !closed {
			closeErr := temporary.Close()
			closed = true
			if err == nil && closeErr != nil {
				err = closeErr
			}
		}
		if err != nil {
			_ = os.Remove(temporaryPath)
		}
	}()
	if _, err := temporary.Write(payload); err != nil {
		return err
	}
	if err := temporary.Chmod(0o644); err != nil {
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	closed = true
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	return nil
}
