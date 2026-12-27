package release

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/r314tive/pgdrill/internal/compatibility"
	"github.com/r314tive/pgdrill/internal/doccheck"
	"github.com/r314tive/pgdrill/internal/durablefs"
	"github.com/r314tive/pgdrill/internal/planner"
)

const (
	versionPackage              = "github.com/r314tive/pgdrill/internal/version"
	maxReleaseSupportFiles      = 4096
	maxReleaseSupportFileBytes  = 16 << 20
	maxReleaseSupportBytes      = 128 << 20
	maxReleaseCommandErrorBytes = 1 << 20
)

type releaseRuntimeModule struct {
	Path    string
	Version string
}

var releaseRuntimeModules = []releaseRuntimeModule{
	{Path: "golang.org/x/sys", Version: "v0.47.0"},
	{Path: "golang.org/x/text", Version: "v0.40.0"},
	{Path: "gopkg.in/yaml.v3", Version: "v3.0.1"},
	{Path: "github.com/ncruces/go-sqlite3", Version: "v0.35.3"},
	{Path: "github.com/ncruces/go-sqlite3-wasm/v3", Version: "v3.2.35304"},
	{Path: "github.com/ncruces/julianday", Version: "v1.0.0"},
}

type Target struct {
	OS   string
	Arch string
}

func (t Target) String() string {
	return t.OS + "/" + t.Arch
}

func DefaultTargets() []Target {
	return []Target{
		{OS: "linux", Arch: "amd64"},
		{OS: "linux", Arch: "arm64"},
		{OS: "darwin", Arch: "amd64"},
		{OS: "darwin", Arch: "arm64"},
	}
}

func ParseTargets(value string) ([]Target, error) {
	if strings.TrimSpace(value) == "" {
		return nil, fmt.Errorf("release targets are required")
	}

	parts := strings.Split(value, ",")
	targets := make([]Target, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		goos, goarch, ok := strings.Cut(part, "/")
		if !ok || goos == "" || goarch == "" || strings.Contains(goarch, "/") {
			return nil, fmt.Errorf("invalid release target %q; expected goos/goarch", part)
		}
		target := Target{OS: goos, Arch: goarch}
		if err := validateTarget(target); err != nil {
			return nil, err
		}
		if _, ok := seen[target.String()]; ok {
			return nil, fmt.Errorf("duplicate release target %q", target)
		}
		seen[target.String()] = struct{}{}
		targets = append(targets, target)
	}
	return targets, nil
}

type Options struct {
	Version   string
	Commit    string
	Date      string
	SourceDir string
	OutputDir string
	GoBinary  string
	Targets   []Target
}

type Artifact struct {
	Name   string
	Path   string
	SHA256 string
}

type Result struct {
	Artifacts     []Artifact
	ChecksumsPath string
}

type releasePublishFile struct {
	Name   string
	Source string
}

type publishedReleaseLink struct {
	Source string
	Target string
}

func Build(ctx context.Context, opts Options) (Result, error) {
	validated, releaseTime, err := validateOptions(opts)
	if err != nil {
		return Result{}, err
	}
	opts = validated
	if err := validateReleaseSource(ctx, opts.SourceDir, opts.Commit); err != nil {
		return Result{}, err
	}
	supportEntries, err := loadReleaseSupportFiles(ctx, opts.SourceDir)
	if err != nil {
		return Result{}, err
	}
	goVersion, err := releaseSupportBody(supportEntries, ".go-version")
	if err != nil {
		return Result{}, err
	}
	expectedGoVersion := "go" + strings.TrimSpace(string(goVersion))
	if expectedGoVersion == "go" {
		return Result{}, fmt.Errorf(".go-version is empty")
	}
	activeGoVersion, err := goVersionForBuild(ctx, opts)
	if err != nil {
		return Result{}, err
	}
	if activeGoVersion != expectedGoVersion {
		return Result{}, fmt.Errorf("release toolchain mismatch: expected %s, got %s", expectedGoVersion, activeGoVersion)
	}

	supportDir, err := os.MkdirTemp("", "pgdrill-release-support-*")
	if err != nil {
		return Result{}, fmt.Errorf("create release support validation directory: %w", err)
	}
	defer os.RemoveAll(supportDir)
	if err := materializeReleaseSupportFiles(supportDir, supportEntries); err != nil {
		return Result{}, err
	}
	if issues, err := doccheck.CheckRepository(supportDir); err != nil {
		return Result{}, fmt.Errorf("validate packaged documentation: %w", err)
	} else if len(issues) != 0 {
		issue := issues[0]
		return Result{}, fmt.Errorf(
			"validate packaged documentation: %s:%d: invalid link %q: %s",
			issue.Source,
			issue.Line,
			issue.Destination,
			issue.Reason,
		)
	}

	compatibilityMatrix, err := releaseSupportBody(supportEntries, "compatibility/matrix.yaml")
	if err != nil {
		return Result{}, err
	}
	matrix, err := compatibility.Parse(compatibilityMatrix)
	if err != nil {
		return Result{}, fmt.Errorf("validate compatibility matrix: %w", err)
	}
	if err := matrix.ValidateReferences(supportDir); err != nil {
		return Result{}, fmt.Errorf("validate compatibility evidence references: %w", err)
	}
	fleetExample, err := releaseSupportBody(supportEntries, "examples/fleet.yaml")
	if err != nil {
		return Result{}, err
	}
	fleet, err := planner.Load(bytes.NewReader(fleetExample), "yaml")
	if err != nil {
		return Result{}, fmt.Errorf("validate fleet example: %w", err)
	}
	plan, err := planner.Build(fleet)
	if err != nil {
		return Result{}, fmt.Errorf("compile fleet example: %w", err)
	}
	if len(plan.Rejections) != 0 {
		return Result{}, fmt.Errorf("fleet example has %d placement rejections", len(plan.Rejections))
	}
	if err := os.MkdirAll(opts.OutputDir, 0o755); err != nil {
		return Result{}, fmt.Errorf("create release output directory: %w", err)
	}

	workDir, err := os.MkdirTemp(opts.OutputDir, ".pgdrill-release-*")
	if err != nil {
		return Result{}, fmt.Errorf("create release work directory: %w", err)
	}
	defer os.RemoveAll(workDir)

	versionName := strings.TrimPrefix(opts.Version, "v")
	artifacts := make([]Artifact, 0, len(opts.Targets))
	for _, target := range opts.Targets {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}

		rootName := fmt.Sprintf("pgdrill_%s_%s_%s", versionName, target.OS, target.Arch)
		binaryPath := filepath.Join(workDir, target.OS+"_"+target.Arch, "pgdrill")
		if err := os.MkdirAll(filepath.Dir(binaryPath), 0o755); err != nil {
			return Result{}, fmt.Errorf("create build directory for %s: %w", target, err)
		}
		if err := buildBinary(ctx, opts, target, binaryPath, releaseTime); err != nil {
			return Result{}, err
		}
		if err := validateReleaseSource(ctx, opts.SourceDir, opts.Commit); err != nil {
			return Result{}, fmt.Errorf("release source changed during artifact construction: %w", err)
		}
		if err := validateReleaseBinaryDependencies(binaryPath, expectedGoVersion); err != nil {
			return Result{}, fmt.Errorf("validate %s binary: %w", target, err)
		}
		binary, err := os.ReadFile(binaryPath)
		if err != nil {
			return Result{}, fmt.Errorf("read %s binary: %w", target, err)
		}

		archiveName := rootName + ".tar.gz"
		archivePath := filepath.Join(workDir, archiveName)
		entries := make([]archiveEntry, 0, len(supportEntries)+1)
		for _, supportEntry := range supportEntries {
			entries = append(entries, archiveEntry{
				Name: filepath.ToSlash(filepath.Join(rootName, supportEntry.Name)),
				Mode: supportEntry.Mode,
				Body: supportEntry.Body,
			})
		}
		entries = append(entries, archiveEntry{
			Name: filepath.ToSlash(filepath.Join(rootName, "pgdrill")),
			Mode: 0o755,
			Body: binary,
		})
		if err := writeTarGz(archivePath, releaseTime, entries); err != nil {
			return Result{}, fmt.Errorf("package %s: %w", target, err)
		}
		digest, err := fileSHA256(archivePath)
		if err != nil {
			return Result{}, fmt.Errorf("checksum %s: %w", target, err)
		}
		artifacts = append(artifacts, Artifact{Name: archiveName, Path: archivePath, SHA256: digest})
	}

	sort.Slice(artifacts, func(i, j int) bool { return artifacts[i].Name < artifacts[j].Name })
	checksumsName := fmt.Sprintf("pgdrill_%s_checksums.txt", versionName)
	checksumsPath := filepath.Join(workDir, checksumsName)
	if err := writeChecksums(checksumsPath, artifacts); err != nil {
		return Result{}, err
	}
	if err := validateReleaseSource(ctx, opts.SourceDir, opts.Commit); err != nil {
		return Result{}, fmt.Errorf("release source changed during artifact construction: %w", err)
	}

	finalChecksumsPath, err := publishReleaseFiles(
		opts.OutputDir,
		artifacts,
		checksumsName,
		checksumsPath,
	)
	if err != nil {
		return Result{}, err
	}
	for i := range artifacts {
		artifacts[i].Path = filepath.Join(opts.OutputDir, artifacts[i].Name)
	}

	return Result{Artifacts: artifacts, ChecksumsPath: finalChecksumsPath}, nil
}

func publishReleaseFiles(
	outputDir string,
	artifacts []Artifact,
	checksumsName,
	checksumsPath string,
) (string, error) {
	files := make([]releasePublishFile, 0, len(artifacts)+1)
	for _, artifact := range artifacts {
		files = append(files, releasePublishFile{Name: artifact.Name, Source: artifact.Path})
	}
	// The checksum manifest is the final commit marker for a complete candidate.
	files = append(files, releasePublishFile{Name: checksumsName, Source: checksumsPath})
	if err := publishReleaseFilesWith(
		outputDir,
		files,
		os.Link,
		durablefs.SyncDirectory,
	); err != nil {
		return "", err
	}
	return filepath.Join(outputDir, checksumsName), nil
}

func publishReleaseFilesWith(
	outputDir string,
	files []releasePublishFile,
	linkFile func(string, string) error,
	syncDirectory func(string) error,
) error {
	if len(files) == 0 {
		return fmt.Errorf("release publication has no files")
	}
	seen := make(map[string]struct{}, len(files))
	existing := make(map[string]bool, len(files))
	for _, file := range files {
		if file.Name == "" || filepath.Base(file.Name) != file.Name {
			return fmt.Errorf("publish release file has invalid name %q", file.Name)
		}
		if _, duplicate := seen[file.Name]; duplicate {
			return fmt.Errorf("publish release file name %q is duplicated", file.Name)
		}
		seen[file.Name] = struct{}{}
		finalPath := filepath.Join(outputDir, file.Name)
		matches, exists, err := releaseFileMatches(file.Source, finalPath)
		if err != nil {
			return fmt.Errorf("preflight release file %s: %w", file.Name, err)
		}
		if exists && !matches {
			return fmt.Errorf("release file %s already exists with different content", file.Name)
		}
		existing[file.Name] = exists
	}
	marker := files[len(files)-1]
	if existing[marker.Name] {
		for _, file := range files[:len(files)-1] {
			if !existing[file.Name] {
				return fmt.Errorf(
					"release commit marker %s exists but release file %s is missing",
					marker.Name,
					file.Name,
				)
			}
		}
		return nil
	}

	created := make([]publishedReleaseLink, 0, len(files))
	rollback := func(cause error) error {
		var rollbackErr error
		for i := len(created) - 1; i >= 0; i-- {
			if err := removePublishedReleaseLink(created[i]); err != nil {
				rollbackErr = errors.Join(rollbackErr, err)
			}
		}
		if len(created) != 0 {
			rollbackErr = errors.Join(rollbackErr, syncDirectory(outputDir))
		}
		if rollbackErr != nil {
			return errors.Join(cause, fmt.Errorf("rollback release publication: %w", rollbackErr))
		}
		return cause
	}

	for _, file := range files {
		if existing[file.Name] {
			continue
		}
		finalPath := filepath.Join(outputDir, file.Name)
		if err := linkFile(file.Source, finalPath); err != nil {
			if errors.Is(err, os.ErrExist) {
				matches, exists, matchErr := releaseFileMatches(file.Source, finalPath)
				if matchErr == nil && exists && matches {
					continue
				}
				if matchErr != nil {
					err = errors.Join(err, matchErr)
				}
			}
			return rollback(fmt.Errorf("publish release file %s: %w", file.Name, err))
		}
		created = append(created, publishedReleaseLink{Source: file.Source, Target: finalPath})
	}
	if len(created) != 0 {
		if err := syncDirectory(outputDir); err != nil {
			return rollback(fmt.Errorf("sync release output directory: %w", err))
		}
	}
	return nil
}

func removePublishedReleaseLink(link publishedReleaseLink) error {
	targetInfo, err := os.Lstat(link.Target)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect published release file %s: %w", link.Target, err)
	}
	if !targetInfo.Mode().IsRegular() {
		return fmt.Errorf("published release file %s was replaced before rollback", link.Target)
	}
	sourceInfo, err := os.Lstat(link.Source)
	if err != nil {
		return fmt.Errorf("inspect staged release file %s during rollback: %w", link.Source, err)
	}
	if !os.SameFile(sourceInfo, targetInfo) {
		return fmt.Errorf("published release file %s was replaced before rollback", link.Target)
	}
	if err := os.Remove(link.Target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove published release file %s: %w", link.Target, err)
	}
	return nil
}

func releaseFileMatches(source, target string) (bool, bool, error) {
	sourceInfo, err := os.Lstat(source)
	if err != nil {
		return false, false, fmt.Errorf("inspect staged file: %w", err)
	}
	if !sourceInfo.Mode().IsRegular() {
		return false, false, fmt.Errorf("staged path is not a regular file")
	}
	targetInfo, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("inspect destination: %w", err)
	}
	if !targetInfo.Mode().IsRegular() {
		return false, true, nil
	}
	if sourceInfo.Size() != targetInfo.Size() {
		return false, true, nil
	}
	sourceDigest, err := fileSHA256(source)
	if err != nil {
		return false, false, fmt.Errorf("checksum staged file: %w", err)
	}
	targetDigest, err := fileSHA256(target)
	if err != nil {
		return false, false, fmt.Errorf("checksum destination: %w", err)
	}
	return sourceDigest == targetDigest, true, nil
}

func validateReleaseSource(ctx context.Context, sourceDir, expectedCommit string) error {
	headOutput, err := runGitBounded(ctx, sourceDir, 256, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return fmt.Errorf("resolve release source HEAD: %w", err)
	}
	head := strings.TrimSpace(string(headOutput))
	if !strings.EqualFold(head, expectedCommit) {
		return fmt.Errorf("release source HEAD %s does not match requested commit %s", head, expectedCommit)
	}

	status, err := runGitBounded(
		ctx,
		sourceDir,
		1<<20,
		"status",
		"--porcelain=v1",
		"-z",
		"--untracked-files=normal",
		"--ignore-submodules=none",
	)
	if err != nil {
		return fmt.Errorf("inspect release source status: %w", err)
	}
	if len(status) != 0 {
		return fmt.Errorf("release source must be a clean checkout of commit %s", expectedCommit)
	}
	return nil
}

func goVersionForBuild(ctx context.Context, opts Options) (string, error) {
	cmd := exec.CommandContext(ctx, opts.GoBinary, "env", "GOVERSION")
	cmd.Dir = opts.SourceDir
	output, err := runCommandBounded(cmd, 4096, maxReleaseCommandErrorBytes)
	if output.stdoutTruncated || output.stderrTruncated {
		return "", fmt.Errorf("resolve release Go version: command output exceeds bounded limit")
	}
	if err != nil {
		return "", fmt.Errorf("resolve release Go version: %w: %s", err, output.detail())
	}
	return strings.TrimSpace(string(output.stdout)), nil
}

func validateOptions(opts Options) (Options, time.Time, error) {
	if err := ValidateVersion(opts.Version); err != nil {
		return Options{}, time.Time{}, err
	}
	if !isHex(opts.Commit) || (len(opts.Commit) != 40 && len(opts.Commit) != 64) {
		return Options{}, time.Time{}, fmt.Errorf("release commit must be a full 40- or 64-character hexadecimal Git object ID")
	}
	releaseTime, err := time.Parse(time.RFC3339, opts.Date)
	if err != nil {
		return Options{}, time.Time{}, fmt.Errorf("release date must be RFC3339: %w", err)
	}
	if opts.SourceDir == "" {
		opts.SourceDir = "."
	}
	if opts.OutputDir == "" {
		opts.OutputDir = "dist"
	}
	sourceDir, err := filepath.Abs(opts.SourceDir)
	if err != nil {
		return Options{}, time.Time{}, fmt.Errorf("resolve release source directory: %w", err)
	}
	outputDir, err := filepath.Abs(opts.OutputDir)
	if err != nil {
		return Options{}, time.Time{}, fmt.Errorf("resolve release output directory: %w", err)
	}
	opts.SourceDir = sourceDir
	opts.OutputDir = outputDir
	if opts.GoBinary == "" {
		opts.GoBinary = "go"
	}
	if len(opts.Targets) == 0 {
		opts.Targets = DefaultTargets()
	}
	seen := make(map[string]struct{}, len(opts.Targets))
	for _, target := range opts.Targets {
		if err := validateTarget(target); err != nil {
			return Options{}, time.Time{}, err
		}
		if _, ok := seen[target.String()]; ok {
			return Options{}, time.Time{}, fmt.Errorf("duplicate release target %q", target)
		}
		seen[target.String()] = struct{}{}
	}
	return opts, releaseTime.UTC().Truncate(time.Second), nil
}

func validateTarget(target Target) error {
	switch target.OS {
	case "linux", "darwin":
	default:
		return fmt.Errorf("unsupported release operating system %q", target.OS)
	}
	switch target.Arch {
	case "amd64", "arm64":
	default:
		return fmt.Errorf("unsupported release architecture %q", target.Arch)
	}
	return nil
}

func buildBinary(ctx context.Context, opts Options, target Target, outputPath string, releaseTime time.Time) error {
	ldflags := releaseLDFlags(opts, releaseTime)
	cmd := exec.CommandContext(
		ctx,
		opts.GoBinary,
		"build",
		"-mod=readonly",
		"-trimpath",
		"-buildvcs=false",
		"-ldflags", ldflags,
		"-o", outputPath,
		"./cmd/pgdrill",
	)
	cmd.Dir = opts.SourceDir
	cmd.Env = buildEnvironment(os.Environ(), target)
	output, err := runCommandBounded(
		cmd,
		maxReleaseCommandErrorBytes,
		maxReleaseCommandErrorBytes,
	)
	if output.stdoutTruncated || output.stderrTruncated {
		return fmt.Errorf("build pgdrill for %s: command output exceeds bounded limit", target)
	}
	if err != nil {
		return fmt.Errorf("build pgdrill for %s: %w: %s", target, err, output.detail())
	}
	return nil
}

func validateReleaseBinaryDependencies(path, expectedGoVersion string) error {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read Go build information: %w", err)
	}
	return validateReleaseBuildInfo(info, expectedGoVersion)
}

func validateReleaseBuildInfo(info *debug.BuildInfo, expectedGoVersion string) error {
	if info == nil {
		return fmt.Errorf("go build information is missing")
	}
	if info.GoVersion != expectedGoVersion {
		return fmt.Errorf(
			"release binary toolchain mismatch: expected %s, got %s",
			expectedGoVersion,
			info.GoVersion,
		)
	}

	expected := make(map[string]string, len(releaseRuntimeModules))
	for _, module := range releaseRuntimeModules {
		if module.Path == "" || module.Version == "" {
			return fmt.Errorf("runtime module notice allowlist contains an empty path or version")
		}
		if _, duplicate := expected[module.Path]; duplicate {
			return fmt.Errorf("runtime module notice allowlist duplicates %s", module.Path)
		}
		expected[module.Path] = module.Version
	}

	observed := make(map[string]string, len(info.Deps))
	var issues []string
	for _, dependency := range info.Deps {
		if dependency == nil {
			issues = append(issues, "nil runtime module")
			continue
		}
		if dependency.Replace != nil {
			issues = append(issues, fmt.Sprintf(
				"replacement %s@%s => %s@%s requires notice review",
				dependency.Path,
				dependency.Version,
				dependency.Replace.Path,
				dependency.Replace.Version,
			))
			continue
		}
		if _, duplicate := observed[dependency.Path]; duplicate {
			issues = append(issues, "duplicate runtime module "+dependency.Path)
			continue
		}
		observed[dependency.Path] = dependency.Version
	}

	for path, version := range observed {
		want, ok := expected[path]
		switch {
		case !ok:
			issues = append(issues, fmt.Sprintf("unexpected runtime module %s@%s", path, version))
		case version != want:
			issues = append(issues, fmt.Sprintf(
				"runtime module %s has version %s, notice allowlist requires %s",
				path,
				version,
				want,
			))
		}
	}
	for path, version := range expected {
		if _, ok := observed[path]; !ok {
			issues = append(issues, fmt.Sprintf("noticed runtime module %s@%s is not linked", path, version))
		}
	}
	if len(issues) != 0 {
		sort.Strings(issues)
		return fmt.Errorf(
			"runtime module set does not match THIRD_PARTY_NOTICES.md: %s",
			strings.Join(issues, "; "),
		)
	}
	return nil
}

func releaseLDFlags(opts Options, releaseTime time.Time) string {
	return strings.Join([]string{
		"-s",
		"-w",
		"-buildid=",
		"-X", versionPackage + ".Version=" + opts.Version,
		"-X", versionPackage + ".Commit=" + opts.Commit,
		"-X", versionPackage + ".Date=" + releaseTime.Format(time.RFC3339),
	}, " ")
}

func buildEnvironment(current []string, target Target) []string {
	env := make([]string, 0, len(current)+8)
	for _, value := range current {
		key, _, _ := strings.Cut(value, "=")
		switch key {
		case "GOOS", "GOARCH", "CGO_ENABLED", "GOFLAGS", "GOEXPERIMENT", "GOENV", "GOWORK", "GOAMD64", "GOARM64":
			continue
		}
		env = append(env, value)
	}
	env = append(env,
		"GOOS="+target.OS,
		"GOARCH="+target.Arch,
		"CGO_ENABLED=0",
		"GOFLAGS=",
		"GOEXPERIMENT=",
		"GOENV=off",
		"GOWORK=off",
	)
	if target.Arch == "amd64" {
		env = append(env, "GOAMD64=v1")
	} else {
		env = append(env, "GOARM64=v8.0")
	}
	return env
}

type archiveEntry struct {
	Name string
	Mode int64
	Body []byte
}

var releaseRootFiles = []string{
	".go-version",
	"CHANGELOG.md",
	"CONTRIBUTING.md",
	"LICENSE",
	"LICENSING.md",
	"NOTICE",
	"README.md",
	"SECURITY.md",
	"SUPPORT.md",
	"THIRD_PARTY_NOTICES.md",
}

// Include only the source files referenced by the compatibility matrix
// and the architecture guide. Relative links must work offline as well.
var releaseEvidenceFiles = []string{
	"internal/adapters/barman/adapter_test.go",
	"internal/adapters/barman/legacy_text_test.go",
	"internal/adapters/pgbackrest/adapter_test.go",
	"internal/adapters/pgprobackup/adapter_test.go",
	"internal/adapters/walg/adapter_test.go",
	"internal/application/publication/service.go",
	"internal/core/crash_test.go",
	"internal/core/decision_test.go",
	"internal/core/engine.go",
	"internal/core/interfaces.go",
	"internal/core/journal.go",
	"internal/core/lifecycle.go",
	"internal/core/operations.go",
	"internal/core/snapshot_test.go",
	"internal/evidence/pitr/stop_test.go",
	"internal/model/execution.go",
	"internal/targets/cnpg/verify_target_test.go",
	"internal/targets/local/target_test.go",
}

// releaseDemoRuntimeFiles are the small, fixed runtime harness required by the
// packaged local demo. They are deliberately listed as files rather than a
// test directory so release archives do not acquire unrelated test code.
var releaseDemoRuntimeFiles = []string{
	"test/integration/lib/history.sh",
	"test/integration/lib/runtime.sh",
	"test/integration/pgbackrest/Dockerfile",
	"test/integration/pgbackrest/pgbackrest.conf",
	"test/integration/pgbackrest/pgdrill-pitr.yaml.tmpl",
	"test/integration/pgbackrest/pgdrill.yaml",
	"test/integration/pgbackrest/run-in-container.sh",
	"test/integration/pgbackrest/run.sh",
	"test/integration/walg/pgdrill-pitr.yaml.tmpl",
	"test/integration/walg/pgdrill-s3-pitr.yaml.tmpl",
	"test/integration/walg/pgdrill-s3.yaml",
	"test/integration/walg/pgdrill.yaml",
	"test/integration/walg/run-in-container.sh",
	"test/integration/walg/run.sh",
}

var releaseSupportDirectories = []string{
	"compatibility",
	"demo",
	"docs",
	"examples",
	"LICENSES",
	"internal/adapters/barman/testdata",
	"internal/adapters/pgbackrest/testdata",
	"internal/adapters/pgprobackup/testdata",
	"internal/adapters/walg/testdata",
}

func loadReleaseSupportFiles(ctx context.Context, sourceDir string) ([]archiveEntry, error) {
	paths, err := trackedReleaseSupportPaths(ctx, sourceDir)
	if err != nil {
		return nil, err
	}
	entries := make([]archiveEntry, 0, len(paths))
	totalBytes := 0
	appendEntry := func(entry archiveEntry) error {
		if len(entries) == maxReleaseSupportFiles {
			return fmt.Errorf("release support files exceed maximum count %d", maxReleaseSupportFiles)
		}
		if len(entry.Body) > maxReleaseSupportBytes-totalBytes {
			return fmt.Errorf("release support files exceed %d total bytes", maxReleaseSupportBytes)
		}
		entries = append(entries, entry)
		totalBytes += len(entry.Body)
		return nil
	}
	for _, tracked := range paths {
		if shouldSkipReleaseSupportPath(tracked.Name) {
			continue
		}
		entry, err := readReleaseSupportFile(ctx, sourceDir, tracked)
		if err != nil {
			return nil, err
		}
		if err := appendEntry(entry); err != nil {
			return nil, err
		}
	}

	present := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		present[entry.Name] = struct{}{}
	}
	for _, name := range releaseRootFiles {
		if _, ok := present[name]; !ok {
			return nil, fmt.Errorf("required release support file %s is not tracked", name)
		}
	}
	if err := validateReleaseSupportPayloads(entries); err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return entries, nil
}

type trackedReleaseSupportFile struct {
	Name     string
	ObjectID string
	Mode     int64
}

func trackedReleaseSupportPaths(ctx context.Context, sourceDir string) ([]trackedReleaseSupportFile, error) {
	args := []string{"ls-files", "--stage", "-z", "--"}
	args = append(args, releaseRootFiles...)
	args = append(args, releaseEvidenceFiles...)
	args = append(args, releaseDemoRuntimeFiles...)
	args = append(args, releaseSupportDirectories...)
	output, err := runGitBounded(ctx, sourceDir, 1<<20, args...)
	if err != nil {
		return nil, fmt.Errorf("list tracked release support files: %w", err)
	}

	paths := make([]trackedReleaseSupportFile, 0, len(releaseRootFiles))
	seen := make(map[string]struct{})
	for _, raw := range bytes.Split(output, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		metadata, pathBytes, ok := bytes.Cut(raw, []byte{'\t'})
		fields := strings.Fields(string(metadata))
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("invalid tracked release support index entry %q", raw)
		}
		mode, objectID, stage := fields[0], fields[1], fields[2]
		if stage != "0" {
			return nil, fmt.Errorf("tracked release support path %q has unresolved index stage %s", pathBytes, stage)
		}
		archiveMode := int64(0)
		switch mode {
		case "100644":
			archiveMode = 0o644
		case "100755":
			archiveMode = 0o755
		default:
			return nil, fmt.Errorf("tracked release support path %q has unsupported Git mode %s", pathBytes, mode)
		}
		if !isHex(objectID) || (len(objectID) != 40 && len(objectID) != 64) {
			return nil, fmt.Errorf("tracked release support path %q has invalid object id", pathBytes)
		}

		name := string(pathBytes)
		clean := filepath.Clean(filepath.FromSlash(name))
		if filepath.IsAbs(clean) || clean == "." || clean == ".." ||
			strings.HasPrefix(filepath.ToSlash(clean), "../") ||
			strings.IndexFunc(name, unicode.IsControl) >= 0 ||
			filepath.ToSlash(clean) != name {
			return nil, fmt.Errorf("invalid tracked release support path %q", name)
		}
		if !isReleaseSupportPath(name) {
			return nil, fmt.Errorf("tracked release support path %q is outside the release roots", name)
		}
		if _, ok := seen[name]; ok {
			return nil, fmt.Errorf("duplicate tracked release support path %q", name)
		}
		if len(paths) == maxReleaseSupportFiles {
			return nil, fmt.Errorf("release support files exceed maximum count %d", maxReleaseSupportFiles)
		}
		seen[name] = struct{}{}
		paths = append(paths, trackedReleaseSupportFile{Name: name, ObjectID: objectID, Mode: archiveMode})
	}
	sort.Slice(paths, func(i, j int) bool { return paths[i].Name < paths[j].Name })
	return paths, nil
}

func isReleaseSupportPath(name string) bool {
	for _, root := range releaseRootFiles {
		if name == root {
			return true
		}
	}
	for _, evidence := range releaseEvidenceFiles {
		if name == evidence {
			return true
		}
	}
	for _, runtime := range releaseDemoRuntimeFiles {
		if name == runtime {
			return true
		}
	}
	for _, root := range releaseSupportDirectories {
		if strings.HasPrefix(name, root+"/") {
			return true
		}
	}
	return false
}

func readReleaseSupportFile(
	ctx context.Context,
	sourceDir string,
	tracked trackedReleaseSupportFile,
) (archiveEntry, error) {
	body, err := runGitBounded(ctx, sourceDir, maxReleaseSupportFileBytes, "cat-file", "blob", tracked.ObjectID)
	if err != nil {
		return archiveEntry{}, fmt.Errorf("read tracked release support file %s: %w", tracked.Name, err)
	}
	return archiveEntry{Name: tracked.Name, Mode: tracked.Mode, Body: body}, nil
}

func releaseSupportBody(entries []archiveEntry, name string) ([]byte, error) {
	for _, entry := range entries {
		if entry.Name == name {
			return entry.Body, nil
		}
	}
	return nil, fmt.Errorf("required release support file %s is not tracked", name)
}

func materializeReleaseSupportFiles(root string, entries []archiveEntry) error {
	for _, entry := range entries {
		var mode os.FileMode
		switch entry.Mode {
		case 0o644:
			mode = 0o644
		case 0o755:
			mode = 0o755
		default:
			return fmt.Errorf("materialize support file %s with unsupported mode %o", entry.Name, entry.Mode)
		}
		path := filepath.Join(root, filepath.FromSlash(entry.Name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("create packaged support directory for %s: %w", entry.Name, err)
		}
		if err := os.WriteFile(path, entry.Body, mode); err != nil {
			return fmt.Errorf("write packaged support file %s: %w", entry.Name, err)
		}
	}
	return nil
}

func runGitBounded(ctx context.Context, sourceDir string, limit int, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", sourceDir}, args...)...)
	output, err := runCommandBounded(cmd, limit, maxReleaseCommandErrorBytes)
	if output.stdoutTruncated {
		return nil, fmt.Errorf("output exceeds %d bytes", limit)
	}
	if output.stderrTruncated {
		return nil, fmt.Errorf("git error output exceeds %d bytes", maxReleaseCommandErrorBytes)
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		detail := strings.TrimSpace(string(output.stderr))
		if detail != "" {
			return nil, fmt.Errorf("%w: %s", err, detail)
		}
		return nil, err
	}
	return output.stdout, nil
}

type boundedCommandOutput struct {
	stdout          []byte
	stderr          []byte
	stdoutTruncated bool
	stderrTruncated bool
}

func (o boundedCommandOutput) detail() string {
	parts := make([]string, 0, 2)
	if value := strings.TrimSpace(string(o.stdout)); value != "" {
		parts = append(parts, value)
	}
	if value := strings.TrimSpace(string(o.stderr)); value != "" {
		parts = append(parts, value)
	}
	return strings.Join(parts, ": ")
}

type boundedCommandWriter struct {
	data      []byte
	limit     int
	truncated bool
	onLimit   func()
}

func (w *boundedCommandWriter) Write(payload []byte) (int, error) {
	remaining := w.limit - len(w.data)
	if remaining > 0 {
		if remaining > len(payload) {
			remaining = len(payload)
		}
		w.data = append(w.data, payload[:remaining]...)
	}
	if remaining < len(payload) {
		if !w.truncated && w.onLimit != nil {
			w.onLimit()
		}
		w.truncated = true
	}
	return len(payload), nil
}

func runCommandBounded(cmd *exec.Cmd, stdoutLimit, stderrLimit int) (boundedCommandOutput, error) {
	var killOnce sync.Once
	kill := func() {
		killOnce.Do(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		})
	}
	stdout := boundedCommandWriter{limit: stdoutLimit, onLimit: kill}
	stderr := boundedCommandWriter{limit: stderrLimit, onLimit: kill}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return boundedCommandOutput{
		stdout:          stdout.data,
		stderr:          stderr.data,
		stdoutTruncated: stdout.truncated,
		stderrTruncated: stderr.truncated,
	}, err
}

func shouldSkipReleaseSupportPath(relativePath string) bool {
	releasePath := filepath.ToSlash(relativePath)
	if strings.HasPrefix(releasePath, "docs/internal/") {
		return true
	}
	parts := strings.Split(releasePath, "/")
	for _, name := range parts[:len(parts)-1] {
		switch name {
		case ".cache", ".git", ".notes", ".state", ".terraform", "bin", "dist":
			return true
		}
	}

	name := parts[len(parts)-1]
	lower := strings.ToLower(name)
	if lower == ".ds_store" || lower == ".gitignore" || lower == ".env" ||
		strings.HasPrefix(lower, ".env.") && lower != ".env.example" {
		return true
	}
	if strings.HasSuffix(lower, ".swp") || strings.HasSuffix(lower, ".swo") ||
		strings.HasSuffix(lower, "~") || strings.HasSuffix(lower, ".test") ||
		strings.HasSuffix(lower, ".coverprofile") || lower == "coverage.out" {
		return true
	}
	if strings.Contains(lower, ".tfstate") || strings.HasSuffix(lower, ".tfvars") ||
		strings.HasSuffix(lower, ".tfvars.json") {
		return true
	}
	if strings.HasSuffix(lower, ".plan") || strings.HasSuffix(lower, ".tfplan") {
		return true
	}
	return lower == "crash.log" || strings.HasPrefix(lower, "crash.") && strings.HasSuffix(lower, ".log")
}

var forbiddenReleaseSupportFragments = []struct {
	value       []byte
	description string
}{
	{value: []byte("/Users/"), description: "a macOS user-home path"},
	{value: []byte(`:\Users\`), description: "a Windows user-home path"},
	{value: []byte("/private/tmp/"), description: "a host temporary path"},
	{value: []byte("/var/folders/"), description: "a macOS temporary path"},
	{value: []byte("_repos_personal"), description: "a private workspace path"},
}

func validateReleaseSupportPayloads(entries []archiveEntry) error {
	for _, entry := range entries {
		for _, forbidden := range forbiddenReleaseSupportFragments {
			if bytes.Contains(entry.Body, forbidden.value) {
				return fmt.Errorf(
					"release support file %s contains %s",
					entry.Name,
					forbidden.description,
				)
			}
		}
	}
	return nil
}

func writeTarGz(path string, modTime time.Time, entries []archiveEntry) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	keep := false
	closed := false
	defer func() {
		if !closed {
			_ = file.Close()
		}
		if !keep {
			_ = os.Remove(path)
		}
	}()

	gzipWriter, err := gzip.NewWriterLevel(file, gzip.BestCompression)
	if err != nil {
		return err
	}
	gzipWriter.Header.ModTime = modTime
	gzipWriter.Header.OS = 255
	tarWriter := tar.NewWriter(gzipWriter)

	sorted := append([]archiveEntry(nil), entries...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	for _, entry := range sorted {
		header := &tar.Header{
			Name:     entry.Name,
			Mode:     entry.Mode,
			Size:     int64(len(entry.Body)),
			ModTime:  modTime,
			Typeflag: tar.TypeReg,
			Format:   tar.FormatUSTAR,
		}
		if err := tarWriter.WriteHeader(header); err != nil {
			_ = tarWriter.Close()
			_ = gzipWriter.Close()
			return err
		}
		if _, err := tarWriter.Write(entry.Body); err != nil {
			_ = tarWriter.Close()
			_ = gzipWriter.Close()
			return err
		}
	}
	if err := tarWriter.Close(); err != nil {
		_ = gzipWriter.Close()
		return err
	}
	if err := gzipWriter.Close(); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	closed = true
	keep = true
	return nil
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func writeChecksums(path string, artifacts []Artifact) error {
	var output strings.Builder
	for _, artifact := range artifacts {
		fmt.Fprintf(&output, "%s  %s\n", artifact.SHA256, artifact.Name)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("write checksums: %w", err)
	}
	keep := false
	defer func() {
		_ = file.Close()
		if !keep {
			_ = os.Remove(path)
		}
	}()
	if _, err := io.WriteString(file, output.String()); err != nil {
		return fmt.Errorf("write checksums: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync checksums: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close checksums: %w", err)
	}
	keep = true
	return nil
}

func isHex(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') && (char < 'A' || char > 'F') {
			return false
		}
	}
	return true
}
