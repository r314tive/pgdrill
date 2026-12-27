package release

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/compatibility"
	"github.com/r314tive/pgdrill/internal/doccheck"
)

func TestParseTargets(t *testing.T) {
	targets, err := ParseTargets("linux/amd64, darwin/arm64")
	if err != nil {
		t.Fatalf("parse targets: %v", err)
	}
	want := []Target{{OS: "linux", Arch: "amd64"}, {OS: "darwin", Arch: "arm64"}}
	if !reflect.DeepEqual(targets, want) {
		t.Fatalf("unexpected targets: got %#v want %#v", targets, want)
	}
}

func TestParseTargetsRejectsUnsupportedAndDuplicateTargets(t *testing.T) {
	for _, value := range []string{"windows/amd64", "linux/386", "linux-amd64", "linux/amd64,linux/amd64"} {
		t.Run(value, func(t *testing.T) {
			if _, err := ParseTargets(value); err == nil {
				t.Fatalf("expected %q to fail", value)
			}
		})
	}
}

func TestWriteTarGzIsDeterministic(t *testing.T) {
	dir := t.TempDir()
	modTime := time.Date(2026, 7, 20, 8, 0, 0, 0, time.UTC)
	entries := []archiveEntry{
		{Name: "pgdrill/pgdrill", Mode: 0o755, Body: []byte("binary")},
		{Name: "pgdrill/LICENSE", Mode: 0o644, Body: []byte("license")},
	}
	first := filepath.Join(dir, "first.tar.gz")
	second := filepath.Join(dir, "second.tar.gz")
	if err := writeTarGz(first, modTime, entries); err != nil {
		t.Fatalf("write first archive: %v", err)
	}
	if err := writeTarGz(second, modTime, entries); err != nil {
		t.Fatalf("write second archive: %v", err)
	}
	firstData, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	secondData, err := os.ReadFile(second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(firstData, secondData) {
		t.Fatal("expected byte-for-byte deterministic archives")
	}

	contents := readArchive(t, first)
	if got, want := contents, map[string]string{"pgdrill/LICENSE": "license", "pgdrill/pgdrill": "binary"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected archive contents: got %#v want %#v", got, want)
	}
}

func TestWriteChecksums(t *testing.T) {
	path := filepath.Join(t.TempDir(), "checksums.txt")
	artifacts := []Artifact{
		{Name: "a.tar.gz", SHA256: strings.Repeat("a", 64)},
		{Name: "b.tar.gz", SHA256: strings.Repeat("b", 64)},
	}
	if err := writeChecksums(path, artifacts); err != nil {
		t.Fatalf("write checksums: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Repeat("a", 64) + "  a.tar.gz\n" + strings.Repeat("b", 64) + "  b.tar.gz\n"
	if string(data) != want {
		t.Fatalf("unexpected checksums:\n%s", data)
	}
}

func TestPublishReleaseFilesIsNoClobberAndTransactional(t *testing.T) {
	newFiles := func(t *testing.T) (string, string, []releasePublishFile) {
		t.Helper()
		staged := t.TempDir()
		output := t.TempDir()
		files := []releasePublishFile{
			{Name: "pgdrill_linux_amd64.tar.gz", Source: filepath.Join(staged, "amd64.tar.gz")},
			{Name: "pgdrill_linux_arm64.tar.gz", Source: filepath.Join(staged, "arm64.tar.gz")},
			{Name: "pgdrill_checksums.txt", Source: filepath.Join(staged, "checksums.txt")},
		}
		for index, file := range files {
			if err := os.WriteFile(file.Source, []byte(fmt.Sprintf("file-%d\n", index)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return staged, output, files
	}
	assertMissing := func(t *testing.T, output string, files []releasePublishFile) {
		t.Helper()
		for _, file := range files {
			if _, err := os.Lstat(filepath.Join(output, file.Name)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("final %s exists after failed publication: %v", file.Name, err)
			}
		}
	}

	t.Run("preflight conflict creates no finals", func(t *testing.T) {
		_, output, files := newFiles(t)
		if err := os.Mkdir(filepath.Join(output, files[len(files)-1].Name), 0o700); err != nil {
			t.Fatal(err)
		}
		err := publishReleaseFilesWith(output, files, os.Link, func(string) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "different content") {
			t.Fatalf("publishReleaseFilesWith() error = %v", err)
		}
		for _, file := range files[:len(files)-1] {
			if _, err := os.Lstat(filepath.Join(output, file.Name)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("final %s exists after preflight failure: %v", file.Name, err)
			}
		}
	})

	for failOrdinal := 1; failOrdinal <= 3; failOrdinal++ {
		t.Run(fmt.Sprintf("publish ordinal %d failure rolls back", failOrdinal), func(t *testing.T) {
			_, output, files := newFiles(t)
			links := 0
			link := func(source, target string) error {
				links++
				if links == failOrdinal {
					return errors.New("injected link failure")
				}
				return os.Link(source, target)
			}
			err := publishReleaseFilesWith(output, files, link, func(string) error { return nil })
			if err == nil || !strings.Contains(err.Error(), "injected link failure") {
				t.Fatalf("publishReleaseFilesWith() error = %v", err)
			}
			assertMissing(t, output, files)
		})
	}

	t.Run("output directory sync failure rolls back all finals", func(t *testing.T) {
		_, output, files := newFiles(t)
		syncs := 0
		syncDirectory := func(string) error {
			syncs++
			if syncs == 1 {
				return errors.New("injected directory sync failure")
			}
			return nil
		}
		err := publishReleaseFilesWith(output, files, os.Link, syncDirectory)
		if err == nil || !strings.Contains(err.Error(), "injected directory sync failure") {
			t.Fatalf("publishReleaseFilesWith() error = %v", err)
		}
		if syncs != 2 {
			t.Fatalf("directory sync calls = %d, want publication and rollback sync", syncs)
		}
		assertMissing(t, output, files)
	})

	t.Run("rollback preserves a replaced final", func(t *testing.T) {
		_, output, files := newFiles(t)
		syncs := 0
		syncDirectory := func(string) error {
			syncs++
			if syncs != 1 {
				return nil
			}
			target := filepath.Join(output, files[0].Name)
			if err := os.Remove(target); err != nil {
				return err
			}
			if err := os.WriteFile(target, []byte("foreign replacement\n"), 0o600); err != nil {
				return err
			}
			return errors.New("injected directory sync failure")
		}
		err := publishReleaseFilesWith(output, files, os.Link, syncDirectory)
		if err == nil || !strings.Contains(err.Error(), "was replaced before rollback") {
			t.Fatalf("publishReleaseFilesWith() error = %v", err)
		}
		foreign, readErr := os.ReadFile(filepath.Join(output, files[0].Name))
		if readErr != nil {
			t.Fatal(readErr)
		}
		if string(foreign) != "foreign replacement\n" {
			t.Fatalf("foreign replacement was modified: %q", foreign)
		}
		for _, file := range files[1:] {
			if _, err := os.Lstat(filepath.Join(output, file.Name)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("transaction-owned final %s was not rolled back: %v", file.Name, err)
			}
		}
	})

	t.Run("byte-identical EEXIST race is idempotent", func(t *testing.T) {
		_, output, files := newFiles(t)
		links := 0
		link := func(source, target string) error {
			links++
			if links != 1 {
				return os.Link(source, target)
			}
			data, err := os.ReadFile(source)
			if err != nil {
				return err
			}
			if err := os.WriteFile(target, data, 0o600); err != nil {
				return err
			}
			return os.ErrExist
		}
		if err := publishReleaseFilesWith(output, files, link, func(string) error { return nil }); err != nil {
			t.Fatalf("publishReleaseFilesWith() error = %v", err)
		}
		for _, file := range files {
			matches, exists, err := releaseFileMatches(file.Source, filepath.Join(output, file.Name))
			if err != nil || !exists || !matches {
				t.Errorf("published file %s: matches=%t exists=%t err=%v", file.Name, matches, exists, err)
			}
		}
	})

	t.Run("different EEXIST race preserves foreign file and rolls back", func(t *testing.T) {
		_, output, files := newFiles(t)
		links := 0
		link := func(source, target string) error {
			links++
			if links != 2 {
				return os.Link(source, target)
			}
			if err := os.WriteFile(target, []byte("foreign\n"), 0o600); err != nil {
				return err
			}
			return os.ErrExist
		}
		err := publishReleaseFilesWith(output, files, link, func(string) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "exists") {
			t.Fatalf("publishReleaseFilesWith() error = %v", err)
		}
		if _, err := os.Lstat(filepath.Join(output, files[0].Name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("first transaction-owned file was not rolled back: %v", err)
		}
		foreign, readErr := os.ReadFile(filepath.Join(output, files[1].Name))
		if readErr != nil {
			t.Fatal(readErr)
		}
		if string(foreign) != "foreign\n" {
			t.Fatalf("foreign raced file was modified: %q", foreign)
		}
		if _, err := os.Lstat(filepath.Join(output, files[2].Name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("checksum commit marker exists after rejected race: %v", err)
		}
	})

	t.Run("different existing asset is preserved", func(t *testing.T) {
		_, output, files := newFiles(t)
		final := filepath.Join(output, files[0].Name)
		if err := os.WriteFile(final, []byte("sentinel\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := publishReleaseFilesWith(output, files, os.Link, func(string) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "different content") {
			t.Fatalf("publishReleaseFilesWith() error = %v", err)
		}
		data, readErr := os.ReadFile(final)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if string(data) != "sentinel\n" {
			t.Fatalf("existing asset was replaced: %q", data)
		}
		for _, file := range files[1:] {
			if _, err := os.Lstat(filepath.Join(output, file.Name)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("unexpected final %s after no-clobber rejection: %v", file.Name, err)
			}
		}
	})

	t.Run("existing commit marker requires a complete matching set", func(t *testing.T) {
		_, output, files := newFiles(t)
		marker := files[len(files)-1]
		markerData, err := os.ReadFile(marker.Source)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(output, marker.Name), markerData, 0o600); err != nil {
			t.Fatal(err)
		}
		err = publishReleaseFilesWith(output, files, os.Link, func(string) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "commit marker") ||
			!strings.Contains(err.Error(), "is missing") {
			t.Fatalf("publishReleaseFilesWith() error = %v", err)
		}
		for _, file := range files[:len(files)-1] {
			if _, err := os.Lstat(filepath.Join(output, file.Name)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("missing artifact %s was created under an existing marker: %v", file.Name, err)
			}
		}
	})

	t.Run("byte-identical retry is idempotent", func(t *testing.T) {
		_, output, files := newFiles(t)
		for _, file := range files {
			data, err := os.ReadFile(file.Source)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(output, file.Name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		links := 0
		err := publishReleaseFilesWith(
			output,
			files,
			func(string, string) error { links++; return nil },
			func(string) error { return nil },
		)
		if err != nil {
			t.Fatalf("publishReleaseFilesWith() error = %v", err)
		}
		if links != 0 {
			t.Fatalf("idempotent retry attempted %d links", links)
		}
	})
}

func TestRunCommandBoundedCapsAndTerminatesOversizedStreams(t *testing.T) {
	for _, stream := range []string{"stdout", "stderr"} {
		t.Run(stream, func(t *testing.T) {
			command := exec.Command(os.Args[0], "-test.run=^TestReleaseBoundedCommandOutputHelper$")
			command.Env = append(os.Environ(), "PGDRILL_RELEASE_OUTPUT_HELPER="+stream)
			output, _ := runCommandBounded(command, 32, 24)
			switch stream {
			case "stdout":
				if !output.stdoutTruncated || string(output.stdout) != strings.Repeat("o", 32) {
					t.Fatalf("bounded stdout = %#v", output)
				}
			case "stderr":
				if !output.stderrTruncated || string(output.stderr) != strings.Repeat("e", 24) {
					t.Fatalf("bounded stderr = %#v", output)
				}
			}
		})
	}
}

func TestBoundedCommandOutputDetail(t *testing.T) {
	for _, tt := range []struct {
		name   string
		output boundedCommandOutput
		want   string
	}{
		{name: "empty", want: ""},
		{name: "stdout", output: boundedCommandOutput{stdout: []byte("  build failed\n")}, want: "build failed"},
		{name: "stderr", output: boundedCommandOutput{stderr: []byte("\ncompiler error  ")}, want: "compiler error"},
		{
			name:   "both streams",
			output: boundedCommandOutput{stdout: []byte("stdout"), stderr: []byte("stderr")},
			want:   "stdout: stderr",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.output.detail(); got != tt.want {
				t.Fatalf("detail() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReleaseBoundedCommandOutputHelper(t *testing.T) {
	switch os.Getenv("PGDRILL_RELEASE_OUTPUT_HELPER") {
	case "stdout":
		_, _ = fmt.Fprint(os.Stdout, strings.Repeat("o", 64))
	case "stderr":
		_, _ = fmt.Fprint(os.Stderr, strings.Repeat("e", 64))
	default:
		t.Skip("subprocess helper")
	}
}

func TestBuildEnvironmentNormalizesReleaseInputs(t *testing.T) {
	current := []string{
		"PATH=/usr/bin",
		"GOTOOLCHAIN=go1.26.5",
		"GOOS=windows",
		"GOARCH=386",
		"CGO_ENABLED=1",
		"GOFLAGS=-race",
		"GOEXPERIMENT=arenas",
		"GOENV=/tmp/goenv",
		"GOWORK=/tmp/go.work",
		"GOAMD64=v3",
		"GOARM64=v9.0",
	}
	env := buildEnvironment(current, Target{OS: "linux", Arch: "amd64"})
	for _, expected := range []string{
		"PATH=/usr/bin",
		"GOTOOLCHAIN=go1.26.5",
		"GOOS=linux",
		"GOARCH=amd64",
		"CGO_ENABLED=0",
		"GOFLAGS=",
		"GOEXPERIMENT=",
		"GOENV=off",
		"GOWORK=off",
		"GOAMD64=v1",
	} {
		if countString(env, expected) != 1 {
			t.Fatalf("expected normalized environment entry %q exactly once in %#v", expected, env)
		}
	}
	for _, forbidden := range []string{"GOOS=windows", "GOARCH=386", "CGO_ENABLED=1", "GOFLAGS=-race", "GOAMD64=v3", "GOARM64=v9.0"} {
		if countString(env, forbidden) != 0 {
			t.Fatalf("unexpected inherited environment entry %q in %#v", forbidden, env)
		}
	}
}

func TestReleaseLDFlagsOmitBuildID(t *testing.T) {
	releaseTime := time.Date(2026, 7, 20, 17, 0, 0, 0, time.UTC)
	commit := strings.Repeat("a", 40)
	flags := releaseLDFlags(Options{Version: "v0.1.0-alpha.9", Commit: commit}, releaseTime)

	for _, expected := range []string{
		"-s",
		"-w",
		"-buildid=",
		versionPackage + ".Version=v0.1.0-alpha.9",
		versionPackage + ".Commit=" + commit,
		versionPackage + ".Date=2026-07-20T17:00:00Z",
	} {
		if !strings.Contains(flags, expected) {
			t.Fatalf("release linker flags %q do not contain %q", flags, expected)
		}
	}
}

func TestValidateReleaseBuildInfo(t *testing.T) {
	valid := func() *debug.BuildInfo {
		return &debug.BuildInfo{
			GoVersion: "go1.26.6",
			Deps: []*debug.Module{
				{Path: "golang.org/x/sys", Version: "v0.47.0"},
				{Path: "golang.org/x/text", Version: "v0.40.0"},
				{Path: "gopkg.in/yaml.v3", Version: "v3.0.1"},
				{Path: "github.com/ncruces/go-sqlite3", Version: "v0.35.3"},
				{Path: "github.com/ncruces/go-sqlite3-wasm/v3", Version: "v3.2.35304"},
				{Path: "github.com/ncruces/julianday", Version: "v1.0.0"},
			},
		}
	}

	if err := validateReleaseBuildInfo(valid(), "go1.26.6"); err != nil {
		t.Fatalf("validate exact build info: %v", err)
	}

	for _, test := range []struct {
		name   string
		mutate func(*debug.BuildInfo)
		want   string
	}{
		{
			name: "toolchain mismatch",
			mutate: func(info *debug.BuildInfo) {
				info.GoVersion = "go1.26.5"
			},
			want: "toolchain mismatch",
		},
		{
			name: "missing module",
			mutate: func(info *debug.BuildInfo) {
				info.Deps = info.Deps[:1]
			},
			want: "is not linked",
		},
		{
			name: "unexpected module",
			mutate: func(info *debug.BuildInfo) {
				info.Deps = append(info.Deps, &debug.Module{Path: "example.com/new", Version: "v1.0.0"})
			},
			want: "unexpected runtime module example.com/new@v1.0.0",
		},
		{
			name: "version mismatch",
			mutate: func(info *debug.BuildInfo) {
				info.Deps[0].Version = "v0.45.0"
			},
			want: "notice allowlist requires v0.47.0",
		},
		{
			name: "replacement",
			mutate: func(info *debug.BuildInfo) {
				info.Deps[0].Replace = &debug.Module{Path: "example.com/fork", Version: "v1.0.0"}
			},
			want: "requires notice review",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			info := valid()
			test.mutate(info)
			err := validateReleaseBuildInfo(info, "go1.26.6")
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("validateReleaseBuildInfo() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateOptionsRequiresFullGitObjectID(t *testing.T) {
	base := Options{
		Version: "v0.1.0-alpha.9",
		Date:    "2026-07-20T17:00:00Z",
		Targets: []Target{{OS: "linux", Arch: "amd64"}},
	}
	for _, commit := range []string{strings.Repeat("a", 40), strings.Repeat("b", 64)} {
		opts := base
		opts.Commit = commit
		if _, _, err := validateOptions(opts); err != nil {
			t.Fatalf("full commit %q rejected: %v", commit, err)
		}
	}

	for _, commit := range []string{"859af58", strings.Repeat("z", 40)} {
		opts := base
		opts.Commit = commit
		if _, _, err := validateOptions(opts); err == nil || !strings.Contains(err.Error(), "full 40- or 64-character") {
			t.Fatalf("commit %q should be rejected, got %v", commit, err)
		}
	}
}

func TestValidateReleaseSourceRequiresExactCleanCommit(t *testing.T) {
	newCommittedFixture := func(t *testing.T) (string, string) {
		t.Helper()
		root := newReleaseFixture(t)
		stageReleaseFixture(t, root)
		runGit(t, root,
			"-c", "user.name=pgdrill test",
			"-c", "user.email=pgdrill@example.invalid",
			"commit", "--quiet", "-m", "fixture",
		)
		return root, strings.TrimSpace(runGitOutput(t, root, "rev-parse", "HEAD"))
	}

	t.Run("clean exact commit", func(t *testing.T) {
		root, commit := newCommittedFixture(t)
		if err := validateReleaseSource(context.Background(), root, commit); err != nil {
			t.Fatalf("validateReleaseSource() error = %v", err)
		}
	})

	t.Run("different commit", func(t *testing.T) {
		root, _ := newCommittedFixture(t)
		err := validateReleaseSource(context.Background(), root, strings.Repeat("a", 40))
		if err == nil || !strings.Contains(err.Error(), "does not match requested commit") {
			t.Fatalf("validateReleaseSource() error = %v", err)
		}
	})

	for _, test := range []struct {
		name   string
		mutate func(*testing.T, string)
	}{
		{
			name: "unstaged tracked change",
			mutate: func(t *testing.T, root string) {
				if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("changed\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "staged change",
			mutate: func(t *testing.T, root string) {
				if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("changed\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				runGit(t, root, "add", "README.md")
			},
		},
		{
			name: "untracked file",
			mutate: func(t *testing.T, root string) {
				if err := os.WriteFile(filepath.Join(root, "untracked.txt"), []byte("local\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, commit := newCommittedFixture(t)
			test.mutate(t, root)
			err := validateReleaseSource(context.Background(), root, commit)
			if err == nil || !strings.Contains(err.Error(), "must be a clean checkout") {
				t.Fatalf("validateReleaseSource() error = %v", err)
			}
		})
	}
}

func TestBuildRejectsDirtySourceBeforePackaging(t *testing.T) {
	root := newReleaseFixture(t)
	stageReleaseFixture(t, root)
	runGit(t, root,
		"-c", "user.name=pgdrill test",
		"-c", "user.email=pgdrill@example.invalid",
		"commit", "--quiet", "-m", "fixture",
	)
	commit := strings.TrimSpace(runGitOutput(t, root, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := Build(context.Background(), Options{
		Version:   "v0.3.0-alpha.15",
		Commit:    commit,
		Date:      "2026-08-11T00:00:00Z",
		SourceDir: root,
		OutputDir: t.TempDir(),
		Targets:   []Target{{OS: "linux", Arch: "amd64"}},
	})
	if err == nil || !strings.Contains(err.Error(), "must be a clean checkout") {
		t.Fatalf("Build() error = %v", err)
	}
}

func TestBuildRejectsSourceChangedDuringArtifactConstruction(t *testing.T) {
	root := newReleaseFixture(t)
	writeReleaseBuildFixture(t, root)
	fakeGo := filepath.Join(root, "fake-go")
	script := `#!/bin/sh
if [ "$1" = "env" ] && [ "$2" = "GOVERSION" ]; then
  printf '%s\n' 'go1.26.6'
  exit 0
fi
if [ "$1" = "build" ]; then
  output=''
  previous=''
  for argument in "$@"; do
    if [ "$previous" = "-o" ]; then
      output="$argument"
      break
    fi
    previous="$argument"
  done
  [ -n "$output" ] || exit 65
  printf '%s\n' 'fake pgdrill binary' > "$output"
  printf '%s\n' 'changed during build' >> ` + shellSingleQuote(filepath.Join(root, "README.md")) + `
  exit 0
fi
exit 64
`
	if err := os.WriteFile(fakeGo, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	stageReleaseFixture(t, root)
	runGit(t, root,
		"-c", "user.name=pgdrill test",
		"-c", "user.email=pgdrill@example.invalid",
		"commit", "--quiet", "-m", "fixture",
	)
	commit := strings.TrimSpace(runGitOutput(t, root, "rev-parse", "HEAD"))

	_, err := Build(context.Background(), Options{
		Version:   "v0.3.0-alpha.15",
		Commit:    commit,
		Date:      "2026-08-11T00:00:00Z",
		SourceDir: root,
		OutputDir: t.TempDir(),
		GoBinary:  fakeGo,
		Targets:   []Target{{OS: "linux", Arch: "amd64"}},
	})
	if err == nil || !strings.Contains(err.Error(), "changed during artifact construction") {
		t.Fatalf("Build() error = %v", err)
	}
}

func TestReleaseSupportFilesAreSelfContained(t *testing.T) {
	root := filepath.Clean(filepath.Join("..", ".."))
	entries, err := loadReleaseSupportFiles(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}

	want := []string{
		"README.md",
		"SUPPORT.md",
		"CHANGELOG.md",
		"LICENSING.md",
		"LICENSES/Apache-2.0.txt",
		"LICENSES/PolyForm-Noncommercial-1.0.0.txt",
		"LICENSES/pgdrill-Internal-Use-1.0.txt",
		"THIRD_PARTY_NOTICES.md",
		"compatibility/matrix.yaml",
		"demo/README.md",
		"demo/yandex-cloud/USER-RUNBOOK.md",
		"docs/README.md",
		"docs/getting-started.md",
		"docs/operator-guide.md",
		"examples/fleet.yaml",
		"test/integration/lib/runtime.sh",
		"test/integration/pgbackrest/run.sh",
		"test/integration/walg/run.sh",
		"internal/adapters/barman/adapter_test.go",
		"internal/adapters/barman/legacy_text_test.go",
		"internal/adapters/barman/testdata/list-backups.json",
		"internal/targets/local/target_test.go",
	}
	names := make(map[string]struct{}, len(entries))
	extracted := t.TempDir()
	for _, entry := range entries {
		if _, exists := names[entry.Name]; exists {
			t.Fatalf("duplicate release support entry %q", entry.Name)
		}
		names[entry.Name] = struct{}{}
	}
	if err := materializeReleaseSupportFiles(extracted, entries); err != nil {
		t.Fatal(err)
	}
	for _, name := range want {
		if _, ok := names[name]; !ok {
			t.Errorf("release support files do not contain %q", name)
		}
	}
	if _, ok := names["docs/internal/bughunt-remediation-2026-08-20.md"]; ok {
		t.Error("release support files contain an internal audit record")
	}
	for name := range names {
		if strings.Contains(name, "/.state/") || strings.Contains(name, "/.terraform/") ||
			strings.HasSuffix(name, ".tfvars") || strings.HasSuffix(name, ".plan") {
			t.Errorf("release support files contain local artifact %q", name)
		}
	}

	issues, err := doccheck.CheckRepository(extracted)
	if err != nil {
		t.Fatal(err)
	}
	for _, issue := range issues {
		t.Errorf("%s:%d: invalid packaged link %q: %s", issue.Source, issue.Line, issue.Destination, issue.Reason)
	}

	matrixPayload, err := os.ReadFile(filepath.Join(extracted, "compatibility", "matrix.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	matrix, err := compatibility.Parse(matrixPayload)
	if err != nil {
		t.Fatal(err)
	}
	if err := matrix.ValidateReferences(extracted); err != nil {
		t.Fatalf("packaged compatibility references are not self-contained: %v", err)
	}
}

func TestLoadReleaseSupportFilesExcludesLocalArtifacts(t *testing.T) {
	root := newReleaseFixture(t)

	want := []string{"demo/kept.txt", "demo/.env.example"}
	for _, name := range want {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.WriteFile(path, []byte("public\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	excluded := []string{
		"demo/.cache/cache.bin",
		"demo/.notes/private.txt",
		"demo/.state/report.json",
		"demo/.terraform/provider",
		"demo/.env.local",
		"demo/editor.swp",
		"demo/coverage.out",
		"demo/terraform.tfstate.backup",
		"docs/internal/review.md",
	}
	for _, name := range excluded {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("private\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	stageReleaseFixture(t, root)
	if err := os.WriteFile(filepath.Join(root, "demo", "untracked-secret.txt"), []byte("private\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	entries, err := loadReleaseSupportFiles(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	names := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		names[entry.Name] = struct{}{}
	}
	for _, name := range want {
		if _, ok := names[name]; !ok {
			t.Errorf("release support files do not contain %q", name)
		}
	}
	for _, name := range excluded {
		if _, ok := names[name]; ok {
			t.Errorf("release support files contain local artifact %q", name)
		}
	}
	if _, ok := names["demo/untracked-secret.txt"]; ok {
		t.Error("release support files contain an untracked file")
	}
}

func TestValidateReleaseSupportPayloadsRejectsHostLocalPaths(t *testing.T) {
	tests := map[string]string{
		"macos home":        "/Users/operator/src/pgdrill",
		"windows home":      `C:\Users\operator\src\pgdrill`,
		"private temp":      "/private/tmp/pgdrill-build",
		"macos temp":        "/var/folders/aa/cache",
		"private workspace": "_repos_personal/pgdrill",
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			err := validateReleaseSupportPayloads([]archiveEntry{{
				Name: "evidence.json",
				Mode: 0o644,
				Body: []byte(body),
			}})
			if err == nil || !strings.Contains(err.Error(), "release support file evidence.json contains") {
				t.Fatalf("validate release payload error = %v", err)
			}
		})
	}
}

func TestValidateReleaseSupportPayloadsAcceptsPortablePaths(t *testing.T) {
	err := validateReleaseSupportPayloads([]archiveEntry{{
		Name: "evidence.json",
		Mode: 0o644,
		Body: []byte(`/workspace/pgdrill/.cache/runtime`),
	}})
	if err != nil {
		t.Fatalf("validate release payload: %v", err)
	}
}

func TestLoadReleaseSupportFilesUsesIndexContentAndMode(t *testing.T) {
	root := newReleaseFixture(t)
	path := filepath.Join(root, "demo", "script.sh")
	if err := os.WriteFile(path, []byte("staged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stageReleaseFixture(t, root)
	runGit(t, root, "update-index", "--chmod=+x", "demo/script.sh")
	if err := os.WriteFile(path, []byte("unstaged\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	entries, err := loadReleaseSupportFiles(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name != "demo/script.sh" {
			continue
		}
		if got, want := string(entry.Body), "staged\n"; got != want {
			t.Fatalf("release support body = %q, want indexed body %q", got, want)
		}
		if got, want := entry.Mode, int64(0o755); got != want {
			t.Fatalf("release support mode = %#o, want indexed mode %#o", got, want)
		}
		return
	}
	t.Fatal("release support files do not contain demo/script.sh")
}

func TestMaterializeReleaseSupportFilesRejectsUnexpectedMode(t *testing.T) {
	err := materializeReleaseSupportFiles(t.TempDir(), []archiveEntry{{
		Name: "README.md",
		Mode: 0o600,
		Body: []byte("content"),
	}})
	if err == nil || !strings.Contains(err.Error(), "unsupported mode 600") {
		t.Fatalf("materializeReleaseSupportFiles() error = %v", err)
	}
}

func TestLoadReleaseSupportFilesRejectsTrackedSymlink(t *testing.T) {
	root := newReleaseFixture(t)
	readme := filepath.Join(root, "README.md")
	if err := os.Remove(readme); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("LICENSE", readme); err != nil {
		t.Skipf("create test symlink: %v", err)
	}
	stageReleaseFixture(t, root)

	_, err := loadReleaseSupportFiles(context.Background(), root)
	if err == nil || !strings.Contains(err.Error(), "unsupported Git mode 120000") {
		t.Fatalf("expected tracked symlink rejection, got %v", err)
	}
}

func TestLoadReleaseSupportFilesRejectsOversizedFile(t *testing.T) {
	root := newReleaseFixture(t)
	path := filepath.Join(root, "README.md")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(maxReleaseSupportFileBytes + 1); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	stageReleaseFixture(t, root)

	_, err = loadReleaseSupportFiles(context.Background(), root)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected oversized release support file rejection, got %v", err)
	}
}

func newReleaseFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, name := range releaseRootFiles {
		if err := os.WriteFile(filepath.Join(root, name), []byte(name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range releaseSupportDirectories {
		if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, root, "init", "--quiet")
	return root
}

func writeReleaseBuildFixture(t *testing.T, root string) {
	t.Helper()
	files := map[string]string{
		".go-version": "1.26.6\n",
		"compatibility/matrix.yaml": `schema_version: pgdrill.compatibility-matrix/v1
updated_at: "2026-08-11"
entries:
  - id: provider.wal-g.fixture
    component: provider
    implementation: wal-g
    evidence_level: fixture
    capabilities: [catalog_discovery]
    recovery_targets: [latest]
    evidence:
      - kind: fixture
        ref: internal/adapters/walg/testdata/catalog.json
    limitations: [Fixture only.]
`,
		"internal/adapters/walg/testdata/catalog.json": "{}\n",
		"examples/fleet.yaml": `schema_version: pgdrill.fleet/v1
max_runs: 1
sources:
  - id: source/main
    revision: sha256:1111111111111111111111111111111111111111111111111111111111111111
    mode: native
    cluster: main
    driver: wal-g
    provider: wal-g
    execution_pool: recovery-lab
target_pools:
  - id: local
    revision: sha256:2222222222222222222222222222222222222222222222222222222222222222
    execution_pool: recovery-lab
    targets:
      - id: restore-01
        revision: sha256:3333333333333333333333333333333333333333333333333333333333333333
        driver: local
        type: local
        work_dir: /tmp/pgdrill
        capacity: 1
        modes: [native]
        source_drivers: [wal-g]
probe_profiles:
  - id: standard
    revision: sha256:4444444444444444444444444444444444444444444444444444444444444444
    probes:
      - type: sql
recovery_policies:
  - id: latest
    revision: sha256:5555555555555555555555555555555555555555555555555555555555555555
    modes: [native]
    backup_selection: {type: latest_available}
    recovery_target: {type: latest}
    assertions: {require_cleanup: true}
drill_sets:
  - id: all
    revision: sha256:6666666666666666666666666666666666666666666666666666666666666666
    source_selector:
      ids: [source/main]
    target_pool: local
    probe_profile: standard
    recovery_policy: latest
    max_runs: 1
`,
	}
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func stageReleaseFixture(t *testing.T, root string) {
	t.Helper()
	runGit(t, root, "add", "--force", "--all")
}

func runGit(t *testing.T, root string, args ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", root}, args...)...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
}

func runGitOutput(t *testing.T, root string, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", root}, args...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
	return string(output)
}

func countString(values []string, target string) int {
	count := 0
	for _, value := range values {
		if value == target {
			count++
		}
	}
	return count
}

func readArchive(t *testing.T, path string) map[string]string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	gzipReader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer gzipReader.Close()
	tarReader := tar.NewReader(gzipReader)
	contents := map[string]string{}
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tarReader)
		if err != nil {
			t.Fatal(err)
		}
		contents[header.Name] = string(body)
	}
	return contents
}
