package compatibility

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/core"
	"github.com/r314tive/pgdrill/internal/jsonutil"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
	buildversion "github.com/r314tive/pgdrill/internal/version"
)

const (
	maxNativeEvidenceFileBytes   = 16 << 20
	maxNativeEvidenceBundleBytes = 64 << 20
	maxNativeEvidenceFiles       = 256
)

var nativeArtifactNamePattern = regexp.MustCompile(`^compatibility-([0-9]+)-([1-9][0-9]*)-full-(amd64|arm64)$`)
var nativeVersionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

type NativeMatrixCell struct {
	ID                string
	Provider          string
	ProviderVersion   string
	PostgreSQLVersion string
	Scopes            []string
}

type NativeCampaignCell struct {
	NativeMatrixCell
	RunDirectory string
}

type NativeCampaign struct {
	ArtifactRoot    string
	Commit          string
	Version         string
	Platform        string
	ObservedAt      string
	GoVersion       string
	MetadataPayload []byte
	SummaryPayload  []byte
	Cells           []NativeCampaignCell
}

type NativeEvidenceBundle struct {
	Files   map[string][]byte
	Entries []Entry
}

type CandidateEvidenceIdentity struct {
	Commit  string
	Version string
}

type nativeRuntimeInventory struct {
	runDirectory string
	values       map[string]string
}

func ParseNativeMatrixDefinition(payload []byte) ([]NativeMatrixCell, error) {
	reader := csv.NewReader(bytes.NewReader(payload))
	reader.Comma = '\t'
	reader.FieldsPerRecord = 5
	records, err := reader.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse native matrix definition: %w", err)
	}
	if len(records) < 2 {
		return nil, fmt.Errorf("native matrix definition must contain a header and at least one cell")
	}
	wantHeader := []string{"cell_id", "provider", "provider_version", "postgresql_version", "scopes"}
	if !equalStrings(records[0], wantHeader) {
		return nil, fmt.Errorf("native matrix definition header is invalid")
	}

	seen := make(map[string]struct{}, len(records)-1)
	cells := make([]NativeMatrixCell, 0, len(records)-1)
	for index, record := range records[1:] {
		line := index + 2
		for column, value := range record {
			if value == "" || strings.TrimSpace(value) != value {
				return nil, fmt.Errorf("native matrix definition line %d column %d must be nonempty without surrounding whitespace", line, column+1)
			}
		}
		if !identifierPattern.MatchString(record[0]) {
			return nil, fmt.Errorf("native matrix definition line %d has invalid cell_id %q", line, record[0])
		}
		if _, exists := seen[record[0]]; exists {
			return nil, fmt.Errorf("native matrix definition line %d duplicates cell_id %q", line, record[0])
		}
		seen[record[0]] = struct{}{}

		layout, ok := nativeProviderLayout(record[1])
		if !ok {
			return nil, fmt.Errorf("native matrix definition line %d has unsupported provider %q", line, record[1])
		}
		_ = layout
		for column, value := range []string{record[2], record[3]} {
			if !nativeVersionPattern.MatchString(value) {
				return nil, fmt.Errorf("native matrix definition line %d column %d has invalid version %q", line, column+3, value)
			}
		}
		scopes := strings.Split(record[4], ",")
		scopeSet := make(map[string]struct{}, len(scopes))
		for _, scope := range scopes {
			switch scope {
			case "current", "postgresql", "providers":
			default:
				return nil, fmt.Errorf("native matrix definition line %d has unsupported scope %q", line, scope)
			}
			if _, exists := scopeSet[scope]; exists {
				return nil, fmt.Errorf("native matrix definition line %d duplicates scope %q", line, scope)
			}
			scopeSet[scope] = struct{}{}
		}
		cells = append(cells, NativeMatrixCell{
			ID:                record[0],
			Provider:          record[1],
			ProviderVersion:   record[2],
			PostgreSQLVersion: record[3],
			Scopes:            scopes,
		})
	}
	return cells, nil
}

func LoadNativeCampaign(artifactRoot string, definition []NativeMatrixCell) (NativeCampaign, error) {
	if len(definition) == 0 {
		return NativeCampaign{}, fmt.Errorf("native matrix definition must not be empty")
	}
	root, err := filepath.Abs(artifactRoot)
	if err != nil {
		return NativeCampaign{}, fmt.Errorf("resolve native artifact root: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return NativeCampaign{}, fmt.Errorf("stat native artifact root: %w", err)
	}
	if !info.IsDir() {
		return NativeCampaign{}, fmt.Errorf("native artifact root is not a directory")
	}

	metadataPath, summaryPath, err := findNativeCampaignFiles(root)
	if err != nil {
		return NativeCampaign{}, err
	}
	metadataPayload, err := readBoundedRegularFile(metadataPath)
	if err != nil {
		return NativeCampaign{}, fmt.Errorf("read native campaign metadata: %w", err)
	}
	metadata, err := parseKeyValuePayload(metadataPayload)
	if err != nil {
		return NativeCampaign{}, fmt.Errorf("parse native campaign metadata: %w", err)
	}
	requiredMetadata := []struct {
		key      string
		expected string
	}{
		{key: "scope", expected: "full"},
		{key: "dirty_tree", expected: "false"},
		{key: "require_clean", expected: "true"},
		{key: "failure_count", expected: "0"},
	}
	for _, requirement := range requiredMetadata {
		if metadata[requirement.key] != requirement.expected {
			return NativeCampaign{}, fmt.Errorf(
				"native campaign metadata %s %q does not match %q",
				requirement.key,
				metadata[requirement.key],
				requirement.expected,
			)
		}
	}
	commit := metadata["commit"]
	if !gitCommitPattern.MatchString(commit) {
		return NativeCampaign{}, fmt.Errorf("native campaign metadata commit must be a full lowercase Git object id")
	}
	architecture := metadata["target_arch"]
	if architecture != "amd64" && architecture != "arm64" {
		return NativeCampaign{}, fmt.Errorf("native campaign target_arch %q is unsupported", architecture)
	}
	goVersion := metadata["go_version"]
	if goVersion == "" {
		return NativeCampaign{}, fmt.Errorf("native campaign go_version is required")
	}
	startedAt, err := time.Parse(time.RFC3339, metadata["started_at"])
	if err != nil {
		return NativeCampaign{}, fmt.Errorf("native campaign started_at is invalid: %w", err)
	}
	finishedAt, err := time.Parse(time.RFC3339, metadata["finished_at"])
	if err != nil {
		return NativeCampaign{}, fmt.Errorf("native campaign finished_at is invalid: %w", err)
	}
	if finishedAt.Before(startedAt) {
		return NativeCampaign{}, fmt.Errorf("native campaign finished_at precedes started_at")
	}
	cellCount, err := strconv.Atoi(metadata["cell_count"])
	if err != nil || cellCount != len(definition) {
		return NativeCampaign{}, fmt.Errorf("native campaign cell_count %q does not match definition count %d", metadata["cell_count"], len(definition))
	}

	summaryPayload, err := readBoundedRegularFile(summaryPath)
	if err != nil {
		return NativeCampaign{}, fmt.Errorf("read native campaign summary: %w", err)
	}
	if err := validateNativeCampaignSummary(summaryPayload, definition); err != nil {
		return NativeCampaign{}, err
	}

	runtimePaths, err := findFilesNamed(root, "runtime.txt")
	if err != nil {
		return NativeCampaign{}, err
	}
	if len(runtimePaths) == 0 {
		return NativeCampaign{}, fmt.Errorf("native artifact contains no runtime inventories")
	}
	if len(runtimePaths) != len(definition) {
		return NativeCampaign{}, fmt.Errorf(
			"native artifact contains %d runtime inventories, want exactly %d",
			len(runtimePaths),
			len(definition),
		)
	}
	runtimeInventories := make([]nativeRuntimeInventory, 0, len(runtimePaths))
	for _, runtimePath := range runtimePaths {
		payload, err := readBoundedRegularFile(runtimePath)
		if err != nil {
			return NativeCampaign{}, fmt.Errorf("read runtime inventory %s: %w", runtimePath, err)
		}
		values, err := parseKeyValuePayload(payload)
		if err != nil {
			return NativeCampaign{}, fmt.Errorf("parse runtime inventory %s: %w", runtimePath, err)
		}
		runtimeInventories = append(runtimeInventories, nativeRuntimeInventory{
			runDirectory: filepath.Dir(runtimePath),
			values:       values,
		})
	}

	campaign := NativeCampaign{
		ArtifactRoot:    root,
		Commit:          commit,
		Platform:        "linux/" + architecture,
		ObservedAt:      startedAt.UTC().Format(time.DateOnly),
		GoVersion:       goVersion,
		MetadataPayload: metadataPayload,
		SummaryPayload:  summaryPayload,
		Cells:           make([]NativeCampaignCell, 0, len(definition)),
	}
	usedRuns := make(map[string]struct{}, len(definition))
	for _, cell := range definition {
		layout, _ := nativeProviderLayout(cell.Provider)
		matches := make([]nativeRuntimeInventory, 0, 1)
		for _, runtime := range runtimeInventories {
			values := runtime.values
			if values["commit"] == commit &&
				values["build_target"] == campaign.Platform &&
				values["postgresql_version"] == cell.PostgreSQLVersion &&
				values[layout.VersionKey] == cell.ProviderVersion {
				matches = append(matches, runtime)
			}
		}
		if len(matches) != 1 {
			return NativeCampaign{}, fmt.Errorf("native cell %q matched %d runtime directories, want 1", cell.ID, len(matches))
		}
		runtime := matches[0]
		runDirectory := runtime.runDirectory
		if _, exists := usedRuns[runDirectory]; exists {
			return NativeCampaign{}, fmt.Errorf("native runtime directory %s matched multiple cells", runDirectory)
		}
		usedRuns[runDirectory] = struct{}{}
		version := runtime.values["version"]
		if version == "" {
			return NativeCampaign{}, fmt.Errorf("native cell %q runtime version is required", cell.ID)
		}
		if err := buildversion.Validate(version); err != nil {
			return NativeCampaign{}, fmt.Errorf("native cell %q runtime version: %w", cell.ID, err)
		}
		if campaign.Version == "" {
			campaign.Version = version
		} else if campaign.Version != version {
			return NativeCampaign{}, fmt.Errorf("native cell %q version %q does not match campaign version %q", cell.ID, version, campaign.Version)
		}
		requiredFiles := []string{"checksums.txt", "report.json", "pitr-report.json", "runtime.txt", "source-state.txt"}
		if cell.Provider == "walg" {
			requiredFiles = append(requiredFiles, "killed-report.json", "recovery-plan.json", "recovery-result.json")
		}
		if err := validateChecksummedFiles(runDirectory, requiredFiles); err != nil {
			return NativeCampaign{}, fmt.Errorf("validate native cell %q checksums: %w", cell.ID, err)
		}
		for _, name := range requiredFiles[1:] {
			if _, err := readBoundedRegularFile(filepath.Join(runDirectory, name)); err != nil {
				return NativeCampaign{}, fmt.Errorf("native cell %q %s: %w", cell.ID, name, err)
			}
		}
		campaign.Cells = append(campaign.Cells, NativeCampaignCell{
			NativeMatrixCell: cell,
			RunDirectory:     runDirectory,
		})
	}
	return campaign, nil
}

func BuildNativeEvidenceBundle(
	campaign NativeCampaign,
	matrix Matrix,
	campaignID string,
	bundleRef string,
	runURL string,
	artifactName string,
) (NativeEvidenceBundle, error) {
	if !identifierPattern.MatchString(campaignID) {
		return NativeEvidenceBundle{}, fmt.Errorf("campaign id %q is invalid", campaignID)
	}
	bundleRef = filepath.ToSlash(filepath.Clean(bundleRef))
	if bundleRef == "." {
		bundleRef = ""
	}
	if bundleRef == ".." || strings.HasPrefix(bundleRef, "../") || filepath.IsAbs(bundleRef) {
		return NativeEvidenceBundle{}, fmt.Errorf("bundle reference must be repository-relative")
	}
	if err := validateNativeSourceIdentity(runURL, artifactName, campaign.Platform); err != nil {
		return NativeEvidenceBundle{}, err
	}

	files := make(map[string][]byte)
	totalBytes := int64(0)
	for name, payload := range map[string][]byte{
		"metadata.txt": campaign.MetadataPayload,
		"summary.tsv":  campaign.SummaryPayload,
	} {
		if err := addNativeEvidenceFile(files, name, append([]byte(nil), payload...), &totalBytes); err != nil {
			return NativeEvidenceBundle{}, err
		}
	}
	entries := make([]Entry, 0, len(campaign.Cells)*2)
	for _, cell := range campaign.Cells {
		for _, name := range []string{"report.json", "pitr-report.json", "runtime.txt", "source-state.txt"} {
			payload, err := readBoundedRegularFile(filepath.Join(cell.RunDirectory, name))
			if err != nil {
				return NativeEvidenceBundle{}, fmt.Errorf("retain native cell %q %s: %w", cell.ID, name, err)
			}
			if err := addNativeEvidenceFile(files, filepath.ToSlash(filepath.Join(cell.ID, name)), payload, &totalBytes); err != nil {
				return NativeEvidenceBundle{}, err
			}
		}
		if cell.Provider == "walg" {
			for _, name := range []string{"killed-report.json", "recovery-plan.json", "recovery-result.json"} {
				payload, err := readBoundedRegularFile(filepath.Join(cell.RunDirectory, name))
				if err != nil {
					return NativeEvidenceBundle{}, fmt.Errorf("retain native WAL-G cell %q %s: %w", cell.ID, name, err)
				}
				if err := addNativeEvidenceFile(files, filepath.ToSlash(filepath.Join(cell.ID, name)), payload, &totalBytes); err != nil {
					return NativeEvidenceBundle{}, err
				}
			}
			if err := validateNativeWALGRecovery(cell, campaign.Version, campaign.Commit); err != nil {
				return NativeEvidenceBundle{}, err
			}
		}

		latest, err := cloneNativeFieldEntry(matrix, campaign, cell, campaignID, bundleRef, model.RecoveryTargetLatest)
		if err != nil {
			return NativeEvidenceBundle{}, err
		}
		if err := validateDrillReport(latest, filepath.Join(cell.RunDirectory, "report.json")); err != nil {
			return NativeEvidenceBundle{}, fmt.Errorf("validate native cell %q latest report: %w", cell.ID, err)
		}
		if err := validateRuntimeInventory(latest, filepath.Join(cell.RunDirectory, "runtime.txt")); err != nil {
			return NativeEvidenceBundle{}, fmt.Errorf("validate native cell %q runtime inventory: %w", cell.ID, err)
		}
		pitr, err := cloneNativeFieldEntry(matrix, campaign, cell, campaignID, bundleRef, model.RecoveryTargetTimestamp)
		if err != nil {
			return NativeEvidenceBundle{}, err
		}
		if err := validateDrillReport(pitr, filepath.Join(cell.RunDirectory, "pitr-report.json")); err != nil {
			return NativeEvidenceBundle{}, fmt.Errorf("validate native cell %q timestamp report: %w", cell.ID, err)
		}
		entries = append(entries, latest, pitr)
	}
	if err := addNativeEvidenceFile(files, "README.md", []byte(renderNativeEvidenceREADME(campaign, runURL, artifactName)), &totalBytes); err != nil {
		return NativeEvidenceBundle{}, err
	}
	if err := addNativeEvidenceFile(files, "SHA256SUMS", renderEvidenceChecksums(files), &totalBytes); err != nil {
		return NativeEvidenceBundle{}, err
	}
	if err := validateNativeEvidenceFiles(files); err != nil {
		return NativeEvidenceBundle{}, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].ID < entries[j].ID })
	return NativeEvidenceBundle{Files: files, Entries: entries}, nil
}

func MergeNativeFieldEntries(matrix Matrix, entries []Entry, observedAt string) (Matrix, error) {
	result := matrix
	result.Entries = append(append([]Entry(nil), matrix.Entries...), entries...)
	sort.Slice(result.Entries, func(i, j int) bool { return result.Entries[i].ID < result.Entries[j].ID })
	if observedAt > result.UpdatedAt {
		result.UpdatedAt = observedAt
	}
	if err := result.Validate(); err != nil {
		return Matrix{}, fmt.Errorf("validate compatibility matrix with native evidence: %w", err)
	}
	return result, nil
}

func MakeStandaloneNativeEvidenceBundle(
	campaign NativeCampaign,
	bundle NativeEvidenceBundle,
) (NativeEvidenceBundle, error) {
	return MakeStandaloneCandidateEvidenceBundle(CandidateEvidenceIdentity{
		Commit:  campaign.Commit,
		Version: campaign.Version,
	}, bundle)
}

func MakeStandaloneCandidateEvidenceBundle(
	identity CandidateEvidenceIdentity,
	bundle NativeEvidenceBundle,
) (NativeEvidenceBundle, error) {
	if !gitCommitPattern.MatchString(identity.Commit) {
		return NativeEvidenceBundle{}, fmt.Errorf("candidate evidence commit must be a full lowercase Git object id")
	}
	if err := buildversion.Validate(identity.Version); err != nil {
		return NativeEvidenceBundle{}, fmt.Errorf("candidate evidence version: %w", err)
	}
	if len(bundle.Entries) == 0 {
		return NativeEvidenceBundle{}, fmt.Errorf("candidate evidence contains no field entries")
	}
	updatedAt := ""
	for _, entry := range bundle.Entries {
		if len(entry.PGDrillCommits) != 1 || entry.PGDrillCommits[0] != identity.Commit ||
			len(entry.PGDrillVersions) != 1 || entry.PGDrillVersions[0] != identity.Version {
			return NativeEvidenceBundle{}, fmt.Errorf("candidate evidence entry %q does not match exact candidate identity", entry.ID)
		}
		if entry.ObservedAt > updatedAt {
			updatedAt = entry.ObservedAt
		}
	}
	standalone := Matrix{
		SchemaVersion: CurrentSchemaVersion,
		UpdatedAt:     updatedAt,
		Entries:       append([]Entry(nil), bundle.Entries...),
	}
	sort.Slice(standalone.Entries, func(i, j int) bool { return standalone.Entries[i].ID < standalone.Entries[j].ID })
	matrixPayload, err := Marshal(standalone)
	if err != nil {
		return NativeEvidenceBundle{}, fmt.Errorf("encode standalone compatibility matrix: %w", err)
	}
	audit, err := standalone.AuditCandidate(identity.Commit, identity.Version)
	if err != nil {
		return NativeEvidenceBundle{}, fmt.Errorf("audit standalone compatibility matrix: %w", err)
	}
	auditPayload, err := json.MarshalIndent(audit, "", "  ")
	if err != nil {
		return NativeEvidenceBundle{}, fmt.Errorf("encode standalone candidate audit: %w", err)
	}
	auditPayload = append(auditPayload, '\n')

	files := make(map[string][]byte, len(bundle.Files)+5)
	for name, payload := range bundle.Files {
		if name != "SHA256SUMS" {
			files[name] = append([]byte(nil), payload...)
		}
	}
	if _, exists := files["README.md"]; !exists {
		files["README.md"] = []byte(renderStandaloneCandidateEvidenceREADME(identity, files, audit))
	}
	files["matrix.yaml"] = matrixPayload
	files["candidate-audit.json"] = auditPayload
	files["candidate-audit.txt"] = []byte(RenderCandidateAuditText(audit))
	files["SHA256SUMS"] = renderEvidenceChecksums(files)
	if err := validateNativeEvidenceFiles(files); err != nil {
		return NativeEvidenceBundle{}, err
	}
	return NativeEvidenceBundle{Files: files, Entries: bundle.Entries}, nil
}

func PrefixEvidenceBundleFiles(prefix string, bundle NativeEvidenceBundle) (NativeEvidenceBundle, error) {
	prefix = filepath.ToSlash(filepath.Clean(prefix))
	if !safeRelativeEvidencePath(prefix) || strings.Contains(prefix, "/") {
		return NativeEvidenceBundle{}, fmt.Errorf("evidence bundle prefix %q is invalid", prefix)
	}
	files := make(map[string][]byte, len(bundle.Files))
	for name, payload := range bundle.Files {
		files[filepath.ToSlash(filepath.Join(prefix, name))] = append([]byte(nil), payload...)
	}
	prefixed := NativeEvidenceBundle{Files: files, Entries: append([]Entry(nil), bundle.Entries...)}
	if err := validateNativeEvidenceFiles(prefixed.Files); err != nil {
		return NativeEvidenceBundle{}, err
	}
	return prefixed, nil
}

func MergeEvidenceBundles(bundles ...NativeEvidenceBundle) (NativeEvidenceBundle, error) {
	merged := NativeEvidenceBundle{Files: make(map[string][]byte)}
	entryIDs := make(map[string]struct{})
	for _, bundle := range bundles {
		for name, payload := range bundle.Files {
			if _, exists := merged.Files[name]; exists {
				return NativeEvidenceBundle{}, fmt.Errorf("evidence bundle file %q is duplicated", name)
			}
			merged.Files[name] = append([]byte(nil), payload...)
		}
		for _, entry := range bundle.Entries {
			if _, exists := entryIDs[entry.ID]; exists {
				return NativeEvidenceBundle{}, fmt.Errorf("evidence bundle entry %q is duplicated", entry.ID)
			}
			entryIDs[entry.ID] = struct{}{}
			merged.Entries = append(merged.Entries, entry)
		}
	}
	if err := validateNativeEvidenceFiles(merged.Files); err != nil {
		return NativeEvidenceBundle{}, err
	}
	sort.Slice(merged.Entries, func(i, j int) bool { return merged.Entries[i].ID < merged.Entries[j].ID })
	return merged, nil
}

func renderStandaloneCandidateEvidenceREADME(
	identity CandidateEvidenceIdentity,
	files map[string][]byte,
	audit CandidateAudit,
) string {
	var output strings.Builder
	output.WriteString("# pgdrill candidate evidence overlay\n\n")
	fmt.Fprintf(&output, "Exact candidate: `%s` at `%s`.\n\n", identity.Version, identity.Commit)
	output.WriteString("This external, checksummed overlay combines retained evidence without changing the source commit embedded in the reports. `matrix.yaml` is the machine-readable exact-candidate view and `candidate-audit.json` / `candidate-audit.txt` report automated and manual release gates.\n\n")
	output.WriteString("## Evidence Sets\n\n")
	for _, directory := range []string{"native", "supplemental"} {
		if _, exists := files[directory+"/README.md"]; exists {
			fmt.Fprintf(&output, "- [`%s`](%s/README.md)\n", directory, directory)
		}
	}
	fmt.Fprintf(&output, "\nAutomated compatibility gaps at packaging time: **%d**. Manual gates remain listed in the audit and are not closed by this artifact.\n", len(audit.AutomatedGaps))
	return output.String()
}

func WriteNativeEvidenceBundle(root string, bundle NativeEvidenceBundle) error {
	if len(bundle.Files) == 0 {
		return fmt.Errorf("native evidence bundle is empty")
	}
	if err := validateNativeEvidenceFiles(bundle.Files); err != nil {
		return err
	}
	if _, err := os.Lstat(root); err == nil {
		return fmt.Errorf("native evidence output already exists: %s", root)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect native evidence output: %w", err)
	}
	parent := filepath.Dir(root)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("create native evidence parent: %w", err)
	}
	stage, err := os.MkdirTemp(parent, ".native-evidence-*")
	if err != nil {
		return fmt.Errorf("create native evidence stage: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(stage)
		}
	}()

	names := make([]string, 0, len(bundle.Files))
	for name := range bundle.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		clean := filepath.Clean(filepath.FromSlash(name))
		path := filepath.Join(stage, clean)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("create native evidence directory: %w", err)
		}
		if err := os.WriteFile(path, bundle.Files[name], 0o644); err != nil {
			return fmt.Errorf("write native evidence file %s: %w", name, err)
		}
	}
	if err := os.Rename(stage, root); err != nil {
		return fmt.Errorf("publish native evidence bundle: %w", err)
	}
	committed = true
	return nil
}

func cloneNativeFieldEntry(
	matrix Matrix,
	campaign NativeCampaign,
	cell NativeCampaignCell,
	campaignID string,
	bundleRef string,
	target model.RecoveryTargetType,
) (Entry, error) {
	layout, _ := nativeProviderLayout(cell.Provider)
	var template *Entry
	for index := range matrix.Entries {
		entry := &matrix.Entries[index]
		if entry.Component != ComponentProvider || entry.EvidenceLevel != EvidenceLevelField ||
			entry.Implementation != layout.Implementation || len(entry.ImplementationVersions) != 1 ||
			entry.ImplementationVersions[0] != cell.ProviderVersion || len(entry.PostgreSQLVersions) != 1 ||
			entry.PostgreSQLVersions[0] != cell.PostgreSQLVersion || len(entry.RecoveryTargets) != 1 ||
			entry.RecoveryTargets[0] != target || hasCapability(*entry, "cross_architecture_functional") {
			continue
		}
		if template == nil || entry.ObservedAt > template.ObservedAt ||
			(entry.ObservedAt == template.ObservedAt && entry.ID > template.ID) {
			template = entry
		}
	}
	if template == nil {
		return Entry{}, fmt.Errorf("native cell %q has no exact non-emulated %s template entry", cell.ID, target)
	}

	entry := *template
	entry.ID = fmt.Sprintf(
		"provider.%s.field.%s-%s-%s-postgresql-%s-%s",
		layout.IDName,
		campaignID,
		layout.IDName,
		versionID(cell.ProviderVersion),
		versionID(cell.PostgreSQLVersion),
		strings.ReplaceAll(campaign.Platform, "/", "-"),
	)
	if target == model.RecoveryTargetTimestamp {
		entry.ID += "-pitr"
	}
	entry.Capabilities = append([]string(nil), template.Capabilities...)
	entry.RecoveryTargets = []model.RecoveryTargetType{target}
	entry.ImplementationVersions = []string{cell.ProviderVersion}
	entry.PGDrillVersions = []string{campaign.Version}
	entry.PGDrillCommits = []string{campaign.Commit}
	entry.PostgreSQLVersions = []string{cell.PostgreSQLVersion}
	entry.Platforms = []string{campaign.Platform}
	entry.ObservedAt = campaign.ObservedAt
	reportName := "report.json"
	if target == model.RecoveryTargetTimestamp {
		reportName = "pitr-report.json"
	}
	entry.Evidence = []EvidenceRef{
		{Kind: EvidenceKindDrillReport, Ref: nativeEvidenceRef(bundleRef, cell.ID, reportName)},
		{Kind: EvidenceKindRuntimeInventory, Ref: nativeEvidenceRef(bundleRef, cell.ID, "runtime.txt")},
		{Kind: EvidenceKindFieldNote, Ref: nativeEvidenceRef(bundleRef, "README.md") + "#validated-scope"},
	}
	entry.Limitations = nativeEvidenceLimitations(cell.Provider, target)
	observedAt, err := time.Parse(time.DateOnly, campaign.ObservedAt)
	if err != nil {
		return Entry{}, fmt.Errorf("validate generated native entry %q observed_at: %w", entry.ID, err)
	}
	if err := entry.validate(observedAt); err != nil {
		return Entry{}, fmt.Errorf("validate generated native entry %q: %w", entry.ID, err)
	}
	return entry, nil
}

type nativeProvider struct {
	Implementation string
	IDName         string
	VersionKey     string
}

func nativeProviderLayout(provider string) (nativeProvider, bool) {
	switch provider {
	case "walg":
		return nativeProvider{Implementation: "wal-g", IDName: "wal-g", VersionKey: "wal_g_version"}, true
	case "barman":
		return nativeProvider{Implementation: "barman", IDName: "barman", VersionKey: "barman_version"}, true
	case "pgbackrest":
		return nativeProvider{Implementation: "pgbackrest", IDName: "pgbackrest", VersionKey: "pgbackrest_version"}, true
	case "pgprobackup":
		return nativeProvider{Implementation: "pg_probackup", IDName: "pg-probackup", VersionKey: "pg_probackup_version"}, true
	default:
		return nativeProvider{}, false
	}
}

func findNativeCampaignFiles(root string) (string, string, error) {
	metadataPaths, err := findFilesNamed(filepath.Join(root, "matrix"), "metadata.txt")
	if err != nil {
		return "", "", err
	}
	if len(metadataPaths) != 1 {
		return "", "", fmt.Errorf("native artifact contains %d matrix metadata files, want 1", len(metadataPaths))
	}
	summaryPath := filepath.Join(filepath.Dir(metadataPaths[0]), "summary.tsv")
	if _, err := readBoundedRegularFile(summaryPath); err != nil {
		return "", "", fmt.Errorf("native campaign summary: %w", err)
	}
	return metadataPaths[0], summaryPath, nil
}

func findFilesNamed(root, name string) ([]string, error) {
	paths := make([]string, 0)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.IsDir() && entry.Name() == name {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk native artifact: %w", err)
	}
	sort.Strings(paths)
	return paths, nil
}

func validateNativeCampaignSummary(payload []byte, definition []NativeMatrixCell) error {
	reader := csv.NewReader(bytes.NewReader(payload))
	reader.Comma = '\t'
	reader.FieldsPerRecord = 8
	records, err := reader.ReadAll()
	if err != nil {
		return fmt.Errorf("parse native campaign summary: %w", err)
	}
	wantHeader := []string{"cell_id", "provider", "provider_version", "postgresql_version", "status", "exit_code", "duration_seconds", "log"}
	if len(records) != len(definition)+1 || !equalStrings(records[0], wantHeader) {
		return fmt.Errorf("native campaign summary shape does not match the full matrix definition")
	}
	for index, cell := range definition {
		record := records[index+1]
		if record[0] != cell.ID || record[1] != cell.Provider || record[2] != cell.ProviderVersion || record[3] != cell.PostgreSQLVersion {
			return fmt.Errorf("native campaign summary row %d does not match definition cell %q", index+2, cell.ID)
		}
		if record[4] != "pass" || record[5] != "0" {
			return fmt.Errorf("native campaign cell %q did not pass", cell.ID)
		}
		if _, err := strconv.ParseUint(record[6], 10, 64); err != nil {
			return fmt.Errorf("native campaign cell %q duration is invalid", cell.ID)
		}
		if record[7] != "logs/"+cell.ID+".log" {
			return fmt.Errorf("native campaign cell %q log reference is invalid", cell.ID)
		}
	}
	return nil
}

func readBoundedRegularFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("path is not a regular file")
	}
	if info.Size() > maxNativeEvidenceFileBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxNativeEvidenceFileBytes)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		return nil, fmt.Errorf("path changed while opening")
	}
	payload, err := io.ReadAll(io.LimitReader(file, maxNativeEvidenceFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(payload) > maxNativeEvidenceFileBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxNativeEvidenceFileBytes)
	}
	return payload, nil
}

func parseKeyValuePayload(payload []byte) (map[string]string, error) {
	values := make(map[string]string)
	reader := bytes.NewBuffer(payload)
	for lineNumber := 1; ; lineNumber++ {
		line, err := reader.ReadString('\n')
		line = strings.TrimSuffix(line, "\n")
		line = strings.TrimSuffix(line, "\r")
		if line != "" {
			key, value, found := strings.Cut(line, "=")
			if !found || !runtimeKeyPattern.MatchString(key) || value == "" {
				return nil, fmt.Errorf("line %d must be a nonempty key=value record", lineNumber)
			}
			if _, exists := values[key]; exists {
				return nil, fmt.Errorf("line %d duplicates key %q", lineNumber, key)
			}
			values[key] = value
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return values, nil
}

func renderNativeEvidenceREADME(campaign NativeCampaign, runURL, artifactName string) string {
	var output strings.Builder
	fmt.Fprintf(&output, "# Native provider compatibility matrix / %s / %s\n\n", campaign.Version, campaign.Platform)
	output.WriteString("## Validated Scope\n\n")
	fmt.Fprintf(
		&output,
		"On %s, GitHub Actions run [%s](%s) completed all %d pinned native provider cells from clean commit `%s`. The retained source artifact was `%s`.\n\n",
		campaign.ObservedAt,
		campaign.Commit[:12],
		runURL,
		len(campaign.Cells),
		campaign.Commit,
		artifactName,
	)
	output.WriteString("Every cell created a checksummed PostgreSQL cluster and a real full backup, archived a post-backup transaction, restored it through the provider, and passed readiness, SQL, `pg_amcheck`, schema-only `pg_dump`, policy, and owned-cleanup checks. Every cell also proved an inclusive timestamp boundary. WAL-G cells additionally exercised killed-attempt reconciliation and a clean retry.\n\n")
	output.WriteString("Retained files are limited to campaign metadata, the exact cell summary, latest and timestamp reports, runtime identities, source boundaries, and WAL-G recovery records. Raw logs, container layers, repositories, databases, and private history stores remain in the expiring CI artifact and are not committed. `SHA256SUMS` covers every other retained file.\n\n")
	output.WriteString("This is functional evidence from disposable local repositories on one GitHub-hosted native Linux runner. It does not establish remote or cloud repositories, production scale or RTO, other backup modes, non-timestamp PITR, customer readiness, or support for versions between exact observations. The candidate archive was checksummed but was not a published or signed release asset.\n")
	return output.String()
}

func renderEvidenceChecksums(files map[string][]byte) []byte {
	names := make([]string, 0, len(files))
	for name := range files {
		if name != "SHA256SUMS" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var output strings.Builder
	for _, name := range names {
		digest := sha256.Sum256(files[name])
		fmt.Fprintf(&output, "%s  %s\n", hex.EncodeToString(digest[:]), filepath.ToSlash(name))
	}
	return []byte(output.String())
}

func nativeEvidenceLimitations(provider string, target model.RecoveryTargetType) []string {
	topology := map[string]string{
		"walg":        "One local filesystem repository does not establish S3-compatible or other remote-storage compatibility.",
		"barman":      "One same-host local-rsync repository does not establish SSH, streaming-backup, or cloud-storage compatibility.",
		"pgbackrest":  "One local filesystem repository does not establish object-storage, remote-host, or TLS repository compatibility.",
		"pgprobackup": "One same-host local filesystem catalog does not establish remote SSH compatibility.",
	}[provider]
	boundary := "Only latest recovery from one full backup with post-backup WAL replay was exercised."
	if target == model.RecoveryTargetTimestamp {
		boundary = "Only one full backup and one inclusive timestamp boundary on timeline 1 were exercised."
	}
	return []string{
		topology,
		boundary,
		"One GitHub-hosted native Linux runner does not establish production scale, performance, RTO, or customer readiness.",
		"The pgdrill candidate archive was checksummed but was not a published or signed release asset.",
	}
}

func versionID(value string) string {
	replacer := strings.NewReplacer(".", "-", "+", "-", "_", "-", "/", "-")
	return strings.Trim(replacer.Replace(strings.ToLower(value)), "-")
}

func nativeEvidenceRef(prefix string, elements ...string) string {
	parts := make([]string, 0, len(elements)+1)
	if prefix != "" {
		parts = append(parts, prefix)
	}
	parts = append(parts, elements...)
	return filepath.ToSlash(filepath.Join(parts...))
}

func validateNativeSourceIdentity(runURL, artifactName, platform string) error {
	artifact := nativeArtifactNamePattern.FindStringSubmatch(artifactName)
	if len(artifact) != 4 {
		return fmt.Errorf("native artifact name %q is invalid", artifactName)
	}
	architecture := strings.TrimPrefix(platform, "linux/")
	if artifact[3] != architecture {
		return fmt.Errorf("native artifact architecture %q does not match campaign platform %q", artifact[3], platform)
	}
	parsed, err := url.ParseRequestURI(runURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host != "github.com" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("native run URL %q is invalid", runURL)
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) != 5 || parts[0] != "r314tive" || parts[1] != "pgdrill-public" || parts[2] != "actions" || parts[3] != "runs" || parts[4] != artifact[1] {
		return fmt.Errorf("native run URL %q does not match artifact %q", runURL, artifactName)
	}
	return nil
}

func validateNativeWALGRecovery(cell NativeCampaignCell, version, commit string) error {
	planPayload, err := readBoundedRegularFile(filepath.Join(cell.RunDirectory, "recovery-plan.json"))
	if err != nil {
		return fmt.Errorf("read native WAL-G cell %q recovery plan: %w", cell.ID, err)
	}
	var plan core.AttemptRecoveryPlan
	if err := jsonutil.DecodeOneStrict(planPayload, &plan); err != nil {
		return fmt.Errorf("decode native WAL-G cell %q recovery plan: %w", cell.ID, err)
	}
	if err := plan.Validate(); err != nil {
		return fmt.Errorf("validate native WAL-G cell %q recovery plan: %w", cell.ID, err)
	}
	if plan.Request.Attempt.Identity.AttemptID != "attempt-1" {
		return fmt.Errorf("native WAL-G cell %q recovery plan does not identify interrupted attempt-1", cell.ID)
	}

	resultPayload, err := readBoundedRegularFile(filepath.Join(cell.RunDirectory, "recovery-result.json"))
	if err != nil {
		return fmt.Errorf("read native WAL-G cell %q recovery result: %w", cell.ID, err)
	}
	var result core.AttemptRecoveryResult
	if err := jsonutil.DecodeOneStrict(resultPayload, &result); err != nil {
		return fmt.Errorf("decode native WAL-G cell %q recovery result: %w", cell.ID, err)
	}
	if err := result.Validate(); err != nil {
		return fmt.Errorf("validate native WAL-G cell %q recovery result: %w", cell.ID, err)
	}
	if result.PlanDigest != plan.Digest || result.Attempt != plan.Request.Attempt.Identity {
		return fmt.Errorf("native WAL-G cell %q recovery result does not match its plan", cell.ID)
	}
	if !result.TargetReadyForRetry || !result.HistoryPreserved || result.SourceReconciliationComplete || len(result.UnresolvedOperations) == 0 {
		return fmt.Errorf("native WAL-G cell %q recovery result does not prove bounded retry readiness", cell.ID)
	}
	if result.CleanupCheckpoint.State != model.OperationStateSucceeded || !result.CleanupCheckpoint.Reconciled {
		return fmt.Errorf("native WAL-G cell %q recovery result does not prove reconciled cleanup", cell.ID)
	}

	retry, err := report.ReadJSONFile(filepath.Join(cell.RunDirectory, "killed-report.json"))
	if err != nil {
		return fmt.Errorf("read native WAL-G cell %q retry report: %w", cell.ID, err)
	}
	identity := plan.Request.Attempt.Identity
	if retry.Status != model.DrillStatusPassed || retry.ID != identity.RunID || retry.AttemptID != "attempt-2" || retry.SpecDigest != identity.SpecDigest {
		return fmt.Errorf("native WAL-G cell %q retry report does not prove a passed attempt-2 for the interrupted run", cell.ID)
	}
	if retry.Provider != model.ProviderWALG || !reflect.DeepEqual(retry.Target, plan.Request.Attempt.Target) {
		return fmt.Errorf("native WAL-G cell %q retry report does not match the recovered provider and target", cell.ID)
	}
	retryVersion, retryCommit, err := parsePGDrillBuild(retry.PGDrillVersion)
	if err != nil {
		return fmt.Errorf("native WAL-G cell %q retry report build identity: %w", cell.ID, err)
	}
	if retryVersion != version || retryCommit != commit {
		return fmt.Errorf("native WAL-G cell %q retry report does not match the campaign build identity", cell.ID)
	}
	return nil
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func addNativeEvidenceFile(files map[string][]byte, name string, payload []byte, totalBytes *int64) error {
	next := *totalBytes + int64(len(payload))
	if len(payload) > maxNativeEvidenceFileBytes {
		return fmt.Errorf("native evidence file %q exceeds %d bytes", name, maxNativeEvidenceFileBytes)
	}
	if next > maxNativeEvidenceBundleBytes {
		return fmt.Errorf("native evidence bundle exceeds %d bytes", maxNativeEvidenceBundleBytes)
	}
	if _, exists := files[name]; exists {
		return fmt.Errorf("native evidence file %q is duplicated", name)
	}
	files[name] = payload
	*totalBytes = next
	return nil
}

func validateNativeEvidenceFiles(files map[string][]byte) error {
	if len(files) > maxNativeEvidenceFiles {
		return fmt.Errorf("native evidence bundle contains %d files, limit is %d", len(files), maxNativeEvidenceFiles)
	}
	totalBytes := int64(0)
	validated := make(map[string][]byte, len(files))
	for name, payload := range files {
		if name == "" || strings.ContainsAny(name, `\:`) {
			return fmt.Errorf("native evidence file path %q is unsafe", name)
		}
		clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(name)))
		if clean != name || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || filepath.IsAbs(clean) {
			return fmt.Errorf("native evidence file path %q is unsafe", name)
		}
		if err := addNativeEvidenceFile(validated, name, payload, &totalBytes); err != nil {
			return err
		}
	}
	return nil
}
