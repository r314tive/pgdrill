package compatibility

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/artifact"
	"github.com/r314tive/pgdrill/internal/history"
	"github.com/r314tive/pgdrill/internal/jsonutil"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
	buildversion "github.com/r314tive/pgdrill/internal/version"
	"gopkg.in/yaml.v3"
)

var candidateEvidenceArtifactNamePattern = regexp.MustCompile(
	`^candidate-evidence-([0-9]+)-([1-9][0-9]*)-linux-(amd64|arm64)$`,
)
var walSegmentPattern = regexp.MustCompile(`^[0-9A-F]{24}$`)
var candidateRuntimeImagePattern = regexp.MustCompile(
	`^tags=(\[[^ ]*\]|null) id=sha256:([0-9a-f]{64}) digests=(\[[^ ]*\]|null) architecture=([A-Za-z0-9_-]+)$`,
)
var candidateLocalRuntimeTagPattern = regexp.MustCompile(
	`^pgdrill\.local/[a-z0-9-]+:(?:sha256-|[0-9]+(?:\.[0-9]+)*-pgdrill-)([0-9a-f]{64})$`,
)

const (
	SupplementalScenarioWALGS3     = "wal-g-s3"
	SupplementalScenarioCNPGPlugin = "cnpg-plugin"

	candidateWALGMinIOVersion       = "RELEASE.2025-04-22T22-12-26Z"
	candidateWALGMinIOClientVersion = "RELEASE.2025-04-16T18-13-26Z"
	candidateCNPGKubernetesVersion  = "1.35.0"
	candidateCNPGPluginVersion      = "0.13.0"
	candidateCNPGCertManagerVersion = "1.21.0"
	candidateCNPGRuntimeImageCount  = 21

	maxSupplementalArtifactFileBytes = 512 << 20
	maxSupplementalArtifactBytes     = 2 << 30
	maxSupplementalArtifactFiles     = 4096
)

type SupplementalMatrixCell struct {
	ID                    string
	Component             Component
	Implementation        string
	ImplementationVersion string
	PostgreSQLVersion     string
	Scenario              string
}

type SupplementalCampaignCell struct {
	SupplementalMatrixCell
	RunDirectory string
	ObservedAt   string
}

type SupplementalCampaign struct {
	ArtifactRoot    string
	Commit          string
	Version         string
	Platform        string
	ObservedAt      string
	GoVersion       string
	StartedAt       time.Time
	FinishedAt      time.Time
	MetadataPayload []byte
	SummaryPayload  []byte
	Cells           []SupplementalCampaignCell
}

type candidateRuntimeImageIdentity struct {
	Tags         []string
	ID           string
	Digests      []string
	Architecture string
}

func ParseSupplementalMatrixDefinition(payload []byte) ([]SupplementalMatrixCell, error) {
	reader := csv.NewReader(bytes.NewReader(payload))
	reader.Comma = '\t'
	reader.FieldsPerRecord = 6
	records, err := reader.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse candidate evidence definition: %w", err)
	}
	if len(records) < 2 {
		return nil, fmt.Errorf("candidate evidence definition must contain a header and at least one cell")
	}
	wantHeader := []string{
		"cell_id",
		"component",
		"implementation",
		"implementation_version",
		"postgresql_version",
		"scenario",
	}
	if !equalStrings(records[0], wantHeader) {
		return nil, fmt.Errorf("candidate evidence definition header is invalid")
	}

	seen := make(map[string]struct{}, len(records)-1)
	cells := make([]SupplementalMatrixCell, 0, len(records)-1)
	for index, record := range records[1:] {
		line := index + 2
		for column, value := range record {
			if value == "" || strings.TrimSpace(value) != value {
				return nil, fmt.Errorf(
					"candidate evidence definition line %d column %d must be nonempty without surrounding whitespace",
					line,
					column+1,
				)
			}
		}
		if !identifierPattern.MatchString(record[0]) {
			return nil, fmt.Errorf("candidate evidence definition line %d has invalid cell_id %q", line, record[0])
		}
		if _, exists := seen[record[0]]; exists {
			return nil, fmt.Errorf("candidate evidence definition line %d duplicates cell_id %q", line, record[0])
		}
		seen[record[0]] = struct{}{}
		component := Component(record[1])
		if !component.IsKnown() || !identifierPattern.MatchString(record[2]) {
			return nil, fmt.Errorf("candidate evidence definition line %d has invalid component identity", line)
		}
		for column, value := range record[3:5] {
			if !nativeVersionPattern.MatchString(value) {
				return nil, fmt.Errorf(
					"candidate evidence definition line %d column %d has invalid version %q",
					line,
					column+4,
					value,
				)
			}
		}
		cell := SupplementalMatrixCell{
			ID:                    record[0],
			Component:             component,
			Implementation:        record[2],
			ImplementationVersion: record[3],
			PostgreSQLVersion:     record[4],
			Scenario:              record[5],
		}
		if err := validateSupplementalCell(cell); err != nil {
			return nil, fmt.Errorf("candidate evidence definition line %d: %w", line, err)
		}
		cells = append(cells, cell)
	}
	return cells, nil
}

func validateSupplementalCell(cell SupplementalMatrixCell) error {
	switch cell.Scenario {
	case SupplementalScenarioWALGS3:
		if cell.Component != ComponentProvider || cell.Implementation != "wal-g" {
			return fmt.Errorf("scenario %q requires provider wal-g", cell.Scenario)
		}
	case SupplementalScenarioCNPGPlugin:
		if cell.Component != ComponentTarget || cell.Implementation != "cnpg" {
			return fmt.Errorf("scenario %q requires target cnpg", cell.Scenario)
		}
	default:
		return fmt.Errorf("scenario %q is unsupported", cell.Scenario)
	}
	return nil
}

func LoadSupplementalCampaign(
	artifactRoot string,
	definition []SupplementalMatrixCell,
) (SupplementalCampaign, error) {
	if len(definition) == 0 {
		return SupplementalCampaign{}, fmt.Errorf("candidate evidence definition must not be empty")
	}
	root, err := filepath.Abs(artifactRoot)
	if err != nil {
		return SupplementalCampaign{}, fmt.Errorf("resolve candidate evidence artifact root: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return SupplementalCampaign{}, fmt.Errorf("stat candidate evidence artifact root: %w", err)
	}
	if !info.IsDir() {
		return SupplementalCampaign{}, fmt.Errorf("candidate evidence artifact root is not a directory")
	}

	searchRoot := filepath.Join(root, "supplemental")
	if _, err := os.Stat(searchRoot); os.IsNotExist(err) {
		searchRoot = root
	} else if err != nil {
		return SupplementalCampaign{}, fmt.Errorf("stat candidate evidence campaign root: %w", err)
	}
	metadataPaths, err := findFilesNamed(searchRoot, "metadata.txt")
	if err != nil {
		return SupplementalCampaign{}, err
	}
	if len(metadataPaths) != 1 {
		return SupplementalCampaign{}, fmt.Errorf(
			"candidate evidence artifact contains %d campaign metadata files, want 1",
			len(metadataPaths),
		)
	}
	metadataPath := metadataPaths[0]
	campaignRoot := filepath.Dir(metadataPath)
	if err := validateSupplementalArtifactManifest(campaignRoot); err != nil {
		return SupplementalCampaign{}, fmt.Errorf("validate candidate evidence artifact: %w", err)
	}
	metadataPayload, err := readBoundedRegularFile(metadataPath)
	if err != nil {
		return SupplementalCampaign{}, fmt.Errorf("read candidate evidence metadata: %w", err)
	}
	metadata, err := parseKeyValuePayload(metadataPayload)
	if err != nil {
		return SupplementalCampaign{}, fmt.Errorf("parse candidate evidence metadata: %w", err)
	}
	for _, requirement := range []struct{ key, value string }{
		{key: "scope", value: "supplemental"},
		{key: "dirty_tree", value: "false"},
		{key: "require_clean", value: "true"},
		{key: "target_os", value: "linux"},
		{key: "failure_count", value: "0"},
	} {
		if metadata[requirement.key] != requirement.value {
			return SupplementalCampaign{}, fmt.Errorf(
				"candidate evidence metadata %s %q does not match %q",
				requirement.key,
				metadata[requirement.key],
				requirement.value,
			)
		}
	}
	commit := metadata["commit"]
	if !gitCommitPattern.MatchString(commit) {
		return SupplementalCampaign{}, fmt.Errorf("candidate evidence metadata commit must be a full lowercase Git object id")
	}
	version := metadata["version"]
	if err := buildversion.Validate(version); err != nil {
		return SupplementalCampaign{}, fmt.Errorf("candidate evidence metadata version: %w", err)
	}
	architecture := metadata["target_arch"]
	if architecture != "amd64" && architecture != "arm64" {
		return SupplementalCampaign{}, fmt.Errorf("candidate evidence target_arch %q is unsupported", architecture)
	}
	goVersion := metadata["go_version"]
	if goVersion == "" {
		return SupplementalCampaign{}, fmt.Errorf("candidate evidence go_version is required")
	}
	startedAt, err := time.Parse(time.RFC3339, metadata["started_at"])
	if err != nil {
		return SupplementalCampaign{}, fmt.Errorf("candidate evidence started_at is invalid: %w", err)
	}
	finishedAt, err := time.Parse(time.RFC3339, metadata["finished_at"])
	if err != nil {
		return SupplementalCampaign{}, fmt.Errorf("candidate evidence finished_at is invalid: %w", err)
	}
	if finishedAt.Before(startedAt) {
		return SupplementalCampaign{}, fmt.Errorf("candidate evidence finished_at precedes started_at")
	}
	if finishedAt.Sub(startedAt) > 4*time.Hour {
		return SupplementalCampaign{}, fmt.Errorf("candidate evidence campaign exceeds the four-hour duration bound")
	}
	cellCount, err := strconv.Atoi(metadata["cell_count"])
	if err != nil || cellCount != len(definition) {
		return SupplementalCampaign{}, fmt.Errorf(
			"candidate evidence cell_count %q does not match definition count %d",
			metadata["cell_count"],
			len(definition),
		)
	}

	summaryPath := filepath.Join(campaignRoot, "summary.tsv")
	summaryPayload, err := readBoundedRegularFile(summaryPath)
	if err != nil {
		return SupplementalCampaign{}, fmt.Errorf("read candidate evidence summary: %w", err)
	}
	runReferences, err := validateSupplementalCampaignSummary(summaryPayload, definition)
	if err != nil {
		return SupplementalCampaign{}, err
	}
	if err := validateChecksummedFiles(campaignRoot, []string{"metadata.txt", "summary.tsv"}); err != nil {
		return SupplementalCampaign{}, fmt.Errorf("validate candidate evidence campaign checksums: %w", err)
	}

	campaign := SupplementalCampaign{
		ArtifactRoot:    root,
		Commit:          commit,
		Version:         version,
		Platform:        "linux/" + architecture,
		ObservedAt:      startedAt.UTC().Format(time.DateOnly),
		GoVersion:       goVersion,
		StartedAt:       startedAt,
		FinishedAt:      finishedAt,
		MetadataPayload: metadataPayload,
		SummaryPayload:  summaryPayload,
		Cells:           make([]SupplementalCampaignCell, 0, len(definition)),
	}
	for index, cell := range definition {
		runDirectory, err := safeSupplementalDirectory(campaignRoot, runReferences[index])
		if err != nil {
			return SupplementalCampaign{}, fmt.Errorf("candidate evidence cell %q run directory: %w", cell.ID, err)
		}
		required := supplementalRequiredFiles(cell.Scenario)
		if err := validateChecksummedFiles(runDirectory, required); err != nil {
			return SupplementalCampaign{}, fmt.Errorf("candidate evidence cell %q checksums: %w", cell.ID, err)
		}
		runtimePayload, err := readBoundedRegularFile(filepath.Join(runDirectory, "runtime.txt"))
		if err != nil {
			return SupplementalCampaign{}, fmt.Errorf("candidate evidence cell %q runtime: %w", cell.ID, err)
		}
		runtime, err := parseKeyValuePayload(runtimePayload)
		if err != nil {
			return SupplementalCampaign{}, fmt.Errorf("candidate evidence cell %q runtime: %w", cell.ID, err)
		}
		if err := validateSupplementalRuntime(campaign, cell, runtime); err != nil {
			return SupplementalCampaign{}, fmt.Errorf("candidate evidence cell %q runtime: %w", cell.ID, err)
		}
		reportNames := []string{"report.json"}
		if cell.Scenario == SupplementalScenarioWALGS3 {
			reportNames = append(reportNames, "pitr-report.json", "killed-report.json")
		}
		var result model.DrillResult
		for reportIndex, name := range reportNames {
			parsed, err := report.ReadJSONFile(filepath.Join(runDirectory, name))
			if err != nil {
				return SupplementalCampaign{}, fmt.Errorf("candidate evidence cell %q %s: %w", cell.ID, name, err)
			}
			if parsed.StartedAt.Before(startedAt) || parsed.FinishedAt.After(finishedAt) {
				return SupplementalCampaign{}, fmt.Errorf("candidate evidence cell %q %s is outside campaign time bounds", cell.ID, name)
			}
			if reportIndex == 0 {
				result = parsed
			}
		}
		observedAt := result.StartedAt.UTC().Format(time.DateOnly)
		if observedAt > campaign.ObservedAt {
			campaign.ObservedAt = observedAt
		}
		campaign.Cells = append(campaign.Cells, SupplementalCampaignCell{
			SupplementalMatrixCell: cell,
			RunDirectory:           runDirectory,
			ObservedAt:             observedAt,
		})
	}
	return campaign, nil
}

func BuildSupplementalEvidenceBundle(
	campaign SupplementalCampaign,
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
	if err := validateCandidateEvidenceSourceIdentity(runURL, artifactName, campaign.Platform); err != nil {
		return NativeEvidenceBundle{}, err
	}
	if err := matrix.Validate(); err != nil {
		return NativeEvidenceBundle{}, fmt.Errorf("validate compatibility templates: %w", err)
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
	entries := make([]Entry, 0, 3)
	for _, cell := range campaign.Cells {
		if err := validateChecksummedFiles(cell.RunDirectory, supplementalRequiredFiles(cell.Scenario)); err != nil {
			return NativeEvidenceBundle{}, fmt.Errorf("candidate evidence cell %q checksums changed after load: %w", cell.ID, err)
		}
		for _, name := range supplementalRequiredFiles(cell.Scenario) {
			payload, err := readBoundedRegularFile(filepath.Join(cell.RunDirectory, filepath.FromSlash(name)))
			if err != nil {
				return NativeEvidenceBundle{}, fmt.Errorf("retain candidate evidence cell %q %s: %w", cell.ID, name, err)
			}
			outputName := name
			if name == "checksums.txt" {
				outputName = "source-checksums.txt"
			}
			if err := addNativeEvidenceFile(
				files,
				filepath.ToSlash(filepath.Join(cell.ID, outputName)),
				payload,
				&totalBytes,
			); err != nil {
				return NativeEvidenceBundle{}, err
			}
		}

		switch cell.Scenario {
		case SupplementalScenarioWALGS3:
			latest, err := cloneSupplementalFieldEntry(
				matrix, campaign, cell, campaignID, bundleRef, model.RecoveryTargetLatest,
			)
			if err != nil {
				return NativeEvidenceBundle{}, err
			}
			pitr, err := cloneSupplementalFieldEntry(
				matrix, campaign, cell, campaignID, bundleRef, model.RecoveryTargetTimestamp,
			)
			if err != nil {
				return NativeEvidenceBundle{}, err
			}
			if err := validateDrillReport(latest, filepath.Join(cell.RunDirectory, "report.json")); err != nil {
				return NativeEvidenceBundle{}, fmt.Errorf("validate candidate evidence cell %q latest report: %w", cell.ID, err)
			}
			if err := validateDrillReport(pitr, filepath.Join(cell.RunDirectory, "pitr-report.json")); err != nil {
				return NativeEvidenceBundle{}, fmt.Errorf("validate candidate evidence cell %q timestamp report: %w", cell.ID, err)
			}
			if err := validateRuntimeInventory(latest, filepath.Join(cell.RunDirectory, "runtime.txt")); err != nil {
				return NativeEvidenceBundle{}, fmt.Errorf("validate candidate evidence cell %q runtime: %w", cell.ID, err)
			}
			if err := validateSupplementalWALGS3(
				cell,
				campaign.Version,
				campaign.Commit,
				campaign.StartedAt,
				campaign.FinishedAt,
			); err != nil {
				return NativeEvidenceBundle{}, err
			}
			entries = append(entries, latest, pitr)
		case SupplementalScenarioCNPGPlugin:
			entry, err := cloneSupplementalFieldEntry(
				matrix, campaign, cell, campaignID, bundleRef, model.RecoveryTargetLatest,
			)
			if err != nil {
				return NativeEvidenceBundle{}, err
			}
			if err := validateDrillReport(entry, filepath.Join(cell.RunDirectory, "report.json")); err != nil {
				return NativeEvidenceBundle{}, fmt.Errorf("validate candidate evidence cell %q report: %w", cell.ID, err)
			}
			if err := validateRuntimeInventory(entry, filepath.Join(cell.RunDirectory, "runtime.txt")); err != nil {
				return NativeEvidenceBundle{}, fmt.Errorf("validate candidate evidence cell %q runtime: %w", cell.ID, err)
			}
			manifest, err := validateSupplementalCNPGPlugin(cell)
			if err != nil {
				return NativeEvidenceBundle{}, err
			}
			if err := addNativeEvidenceFile(
				files,
				filepath.ToSlash(filepath.Join(cell.ID, "recovery-manifest.yaml")),
				manifest,
				&totalBytes,
			); err != nil {
				return NativeEvidenceBundle{}, err
			}
			entries = append(entries, entry)
		default:
			return NativeEvidenceBundle{}, fmt.Errorf("candidate evidence cell %q has unsupported scenario %q", cell.ID, cell.Scenario)
		}
	}
	if err := addNativeEvidenceFile(
		files,
		"README.md",
		[]byte(renderSupplementalEvidenceREADME(campaign, runURL, artifactName)),
		&totalBytes,
	); err != nil {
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

func validateSupplementalRuntime(
	campaign SupplementalCampaign,
	cell SupplementalMatrixCell,
	values map[string]string,
) error {
	for key, expected := range map[string]string{
		"build_source": "release_archive",
		"build_target": campaign.Platform,
		"commit":       campaign.Commit,
		"version":      campaign.Version,
	} {
		if values[key] != expected {
			return fmt.Errorf("%s %q does not match %q", key, values[key], expected)
		}
	}
	architecture := strings.TrimPrefix(campaign.Platform, "linux/")
	dockerArchitecture, ok := normalizeArchitecture(values["docker_arch"])
	if !ok || dockerArchitecture != architecture {
		return fmt.Errorf("docker_arch %q does not match campaign platform %q", values["docker_arch"], campaign.Platform)
	}
	if !strings.Contains(values["go"], " "+campaign.GoVersion+" ") {
		return fmt.Errorf("go runtime %q does not include campaign toolchain %q", values["go"], campaign.GoVersion)
	}
	switch cell.Scenario {
	case SupplementalScenarioWALGS3:
		for key, expected := range map[string]string{
			"wal_g_version":                   cell.ImplementationVersion,
			"postgresql_version":              cell.PostgreSQLVersion,
			"storage_backend":                 "s3-compatible",
			"storage_network":                 "internal",
			"storage_endpoint":                "http://minio:9000",
			"storage_bucket":                  "pgdrill-walg",
			"container_image_architecture":    architecture,
			"minio_image_architecture":        architecture,
			"minio_image_version":             candidateWALGMinIOVersion,
			"minio_client_image_architecture": architecture,
			"minio_client_image_version":      candidateWALGMinIOClientVersion,
		} {
			if values[key] != expected {
				return fmt.Errorf("%s %q does not match %q", key, values[key], expected)
			}
		}
		for _, key := range []string{"container_image_id", "minio_image_id", "minio_client_image_id"} {
			if err := requireRuntimeSHA256(values, key, true); err != nil {
				return err
			}
		}
		if err := requireRuntimeSHA256(values, "wal_g_sha256", false); err != nil {
			return err
		}
	case SupplementalScenarioCNPGPlugin:
		for key, expected := range map[string]string{
			"cnpg_version":                cell.ImplementationVersion,
			"postgresql_version":          cell.PostgreSQLVersion,
			"recovery_mode":               "plugin",
			"kubernetes_version":          candidateCNPGKubernetesVersion,
			"kubectl":                     "v" + candidateCNPGKubernetesVersion,
			"barman_cloud_plugin_version": candidateCNPGPluginVersion,
			"cert_manager":                candidateCNPGCertManagerVersion,
		} {
			if values[key] != expected {
				return fmt.Errorf("%s %q does not match %q", key, values[key], expected)
			}
		}
		if !strings.HasPrefix(values["kind"], "kind v0.31.0 ") {
			return fmt.Errorf("kind runtime %q does not identify pinned v0.31.0", values["kind"])
		}
		runtimeVersion, runtimeCommit, err := parsePGDrillBuild(values["pgdrill"])
		if err != nil || runtimeVersion != campaign.Version || runtimeCommit != campaign.Commit {
			return fmt.Errorf("CNPG runtime pgdrill identity does not match the campaign")
		}
		for _, key := range []string{
			"kind_binary_sha256",
			"kubectl_binary_sha256",
			"cnpg_upstream_manifest_sha256",
			"cnpg_pinned_manifest_sha256",
			"plugin_upstream_manifest_sha256",
			"plugin_pinned_manifest_sha256",
			"cert_manager_upstream_manifest_sha256",
			"cert_manager_pinned_manifest_sha256",
		} {
			if err := requireRuntimeSHA256(values, key, false); err != nil {
				return err
			}
		}
		if err := validateCandidateCNPGImageInventory(values, architecture); err != nil {
			return err
		}
	}
	return nil
}

func validateCandidateCNPGImageInventory(values map[string]string, architecture string) error {
	imageCount := 0
	for key := range values {
		if strings.HasPrefix(key, "image_") {
			imageCount++
		}
	}
	if imageCount != candidateCNPGRuntimeImageCount {
		return fmt.Errorf("CNPG runtime inventory contains %d images, want %d", imageCount, candidateCNPGRuntimeImageCount)
	}

	images := make([]candidateRuntimeImageIdentity, candidateCNPGRuntimeImageCount)
	for index := 1; index <= candidateCNPGRuntimeImageCount; index++ {
		key := fmt.Sprintf("image_%02d", index)
		identity, err := parseCandidateRuntimeImageIdentity(values[key])
		if err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		imageArchitecture, ok := normalizeArchitecture(identity.Architecture)
		if !ok || imageArchitecture != architecture {
			return fmt.Errorf("%s architecture %q does not match %q", key, identity.Architecture, architecture)
		}
		if index == 1 || index%2 == 0 {
			if len(identity.Digests) == 0 {
				return fmt.Errorf("%s source image has no pullable digest", key)
			}
		}
		images[index-1] = identity
	}

	for runtimeIndex := 3; runtimeIndex <= candidateCNPGRuntimeImageCount; runtimeIndex += 2 {
		source := images[runtimeIndex-2]
		runtimeImage := images[runtimeIndex-1]
		digest, err := candidateRuntimeTagDigest(runtimeImage.Tags)
		if err != nil {
			return fmt.Errorf("image_%02d: %w", runtimeIndex, err)
		}
		if !candidateSourceHasDigest(source.Digests, digest) {
			return fmt.Errorf("image_%02d local tag is not bound to image_%02d source digest", runtimeIndex, runtimeIndex-1)
		}
		if runtimeIndex <= 13 && runtimeImage.ID != source.ID {
			return fmt.Errorf("image_%02d runtime tag does not resolve to image_%02d source image ID", runtimeIndex, runtimeIndex-1)
		}
	}
	return nil
}

func parseCandidateRuntimeImageIdentity(value string) (candidateRuntimeImageIdentity, error) {
	matches := candidateRuntimeImagePattern.FindStringSubmatch(value)
	if len(matches) != 5 {
		return candidateRuntimeImageIdentity{}, fmt.Errorf("does not contain a complete image identity")
	}
	identity := candidateRuntimeImageIdentity{ID: matches[2], Architecture: matches[4]}
	if err := jsonutil.DecodeOneStrict([]byte(matches[1]), &identity.Tags); err != nil {
		return candidateRuntimeImageIdentity{}, fmt.Errorf("decode image tags: %w", err)
	}
	if err := jsonutil.DecodeOneStrict([]byte(matches[3]), &identity.Digests); err != nil {
		return candidateRuntimeImageIdentity{}, fmt.Errorf("decode image digests: %w", err)
	}
	if len(identity.Tags) == 0 && len(identity.Digests) == 0 {
		return candidateRuntimeImageIdentity{}, fmt.Errorf("has neither a tag nor a pullable digest")
	}
	seen := make(map[string]struct{}, len(identity.Tags)+len(identity.Digests))
	for _, tag := range identity.Tags {
		if tag == "" {
			return candidateRuntimeImageIdentity{}, fmt.Errorf("contains an empty image tag")
		}
		key := "tag:" + tag
		if _, exists := seen[key]; exists {
			return candidateRuntimeImageIdentity{}, fmt.Errorf("duplicates image tag %q", tag)
		}
		seen[key] = struct{}{}
	}
	for _, digest := range identity.Digests {
		if !isSHA256ImageIdentity(digest) || strings.HasPrefix(digest, "sha256:") {
			return candidateRuntimeImageIdentity{}, fmt.Errorf("contains invalid pullable digest %q", digest)
		}
		key := "digest:" + digest
		if _, exists := seen[key]; exists {
			return candidateRuntimeImageIdentity{}, fmt.Errorf("duplicates image digest %q", digest)
		}
		seen[key] = struct{}{}
	}
	return identity, nil
}

func candidateRuntimeTagDigest(tags []string) (string, error) {
	var digest string
	for _, tag := range tags {
		matches := candidateLocalRuntimeTagPattern.FindStringSubmatch(tag)
		if len(matches) != 2 {
			continue
		}
		if digest != "" && digest != matches[1] {
			return "", fmt.Errorf("contains conflicting pgdrill.local digest tags")
		}
		digest = matches[1]
	}
	if digest == "" {
		return "", fmt.Errorf("has no content-addressed pgdrill.local runtime tag")
	}
	return digest, nil
}

func candidateSourceHasDigest(digests []string, expected string) bool {
	suffix := "@sha256:" + expected
	for _, digest := range digests {
		if strings.HasSuffix(digest, suffix) {
			return true
		}
	}
	return false
}

func requireRuntimeSHA256(values map[string]string, key string, prefixed bool) error {
	value := values[key]
	if prefixed {
		if !strings.HasPrefix(value, "sha256:") {
			return fmt.Errorf("%s is not a SHA-256 identity", key)
		}
		value = strings.TrimPrefix(value, "sha256:")
	}
	if !sha256Pattern.MatchString(value) {
		return fmt.Errorf("%s is not a SHA-256 digest", key)
	}
	return nil
}

func cloneSupplementalFieldEntry(
	matrix Matrix,
	campaign SupplementalCampaign,
	cell SupplementalCampaignCell,
	campaignID string,
	bundleRef string,
	target model.RecoveryTargetType,
) (Entry, error) {
	requiredCapability := "s3_compatible_object_storage"
	if cell.Scenario == SupplementalScenarioCNPGPlugin {
		requiredCapability = "barman_cloud_plugin_recovery"
	}
	var template *Entry
	for index := range matrix.Entries {
		entry := &matrix.Entries[index]
		if entry.Component != cell.Component || entry.EvidenceLevel != EvidenceLevelField ||
			entry.Implementation != cell.Implementation || len(entry.ImplementationVersions) != 1 ||
			entry.ImplementationVersions[0] != cell.ImplementationVersion || len(entry.RecoveryTargets) != 1 ||
			entry.RecoveryTargets[0] != target || !hasCapability(*entry, requiredCapability) {
			continue
		}
		if template == nil || entry.ObservedAt > template.ObservedAt ||
			(entry.ObservedAt == template.ObservedAt && entry.ID > template.ID) {
			template = entry
		}
	}
	if template == nil {
		return Entry{}, fmt.Errorf(
			"candidate evidence cell %q has no exact %s template for %s",
			cell.ID,
			cell.ImplementationVersion,
			target,
		)
	}

	entry := *template
	entry.ID = fmt.Sprintf(
		"%s.%s.field.%s-%s-%s-postgresql-%s-%s",
		cell.Component,
		cell.Implementation,
		campaignID,
		versionID(cell.ImplementationVersion),
		versionID(cell.Scenario),
		versionID(cell.PostgreSQLVersion),
		strings.ReplaceAll(campaign.Platform, "/", "-"),
	)
	if target == model.RecoveryTargetTimestamp {
		entry.ID += "-pitr"
	}
	entry.Capabilities = append([]string(nil), template.Capabilities...)
	entry.RecoveryTargets = []model.RecoveryTargetType{target}
	entry.ImplementationVersions = []string{cell.ImplementationVersion}
	entry.PGDrillVersions = []string{campaign.Version}
	entry.PGDrillCommits = []string{campaign.Commit}
	entry.PostgreSQLVersions = []string{cell.PostgreSQLVersion}
	entry.Platforms = []string{campaign.Platform}
	entry.ObservedAt = cell.ObservedAt
	reportName := "report.json"
	if target == model.RecoveryTargetTimestamp {
		reportName = "pitr-report.json"
	}
	entry.Evidence = []EvidenceRef{
		{Kind: EvidenceKindDrillReport, Ref: nativeEvidenceRef(bundleRef, cell.ID, reportName)},
		{Kind: EvidenceKindRuntimeInventory, Ref: nativeEvidenceRef(bundleRef, cell.ID, "runtime.txt")},
		{Kind: EvidenceKindFieldNote, Ref: nativeEvidenceRef(bundleRef, "README.md") + "#validated-scope"},
	}
	entry.Limitations = supplementalEvidenceLimitations(cell.Scenario, target)
	observedAt, err := time.Parse(time.DateOnly, cell.ObservedAt)
	if err != nil {
		return Entry{}, fmt.Errorf("validate generated candidate evidence entry %q observed_at: %w", entry.ID, err)
	}
	if err := entry.validate(observedAt); err != nil {
		return Entry{}, fmt.Errorf("validate generated candidate evidence entry %q: %w", entry.ID, err)
	}
	return entry, nil
}

func validateSupplementalWALGS3(
	cell SupplementalCampaignCell,
	version,
	commit string,
	campaignStartedAt,
	campaignFinishedAt time.Time,
) error {
	statePayload, err := readBoundedRegularFile(filepath.Join(cell.RunDirectory, "source-state.txt"))
	if err != nil {
		return fmt.Errorf("read candidate WAL-G S3 source state: %w", err)
	}
	state, err := parseKeyValuePayload(statePayload)
	if err != nil {
		return fmt.Errorf("parse candidate WAL-G S3 source state: %w", err)
	}
	stateVersion, stateCommit, err := parsePGDrillBuild(state["pgdrill"])
	if err != nil || stateVersion != version || stateCommit != commit {
		return fmt.Errorf("candidate WAL-G S3 source state does not match the campaign build identity")
	}
	for key, expected := range map[string]string{
		"storage_backend":             "s3-compatible",
		"latest_recovery_source_rows": "101",
		"source_rows_after_target":    "102",
	} {
		if state[key] != expected {
			return fmt.Errorf("candidate WAL-G S3 source state %s %q does not match %q", key, state[key], expected)
		}
	}
	if _, err := time.Parse(time.RFC3339Nano, state["timestamp_recovery_target"]); err != nil {
		return fmt.Errorf("candidate WAL-G S3 recovery target is invalid: %w", err)
	}
	for _, pair := range [][2]string{
		{"sentinel_wal", "last_archived_wal"},
		{"post_target_wal", "last_archived_post_target_wal"},
	} {
		if !walSegmentPattern.MatchString(state[pair[0]]) || state[pair[0]] != state[pair[1]] {
			return fmt.Errorf("candidate WAL-G S3 source state does not prove archived %s", pair[0])
		}
	}
	var catalog []map[string]any
	if err := jsonutil.DecodeOneStrict([]byte(state["backup_catalog"]), &catalog); err != nil || len(catalog) != 1 {
		return fmt.Errorf("candidate WAL-G S3 source state has invalid backup catalog")
	}
	latest, err := report.ReadJSONFile(filepath.Join(cell.RunDirectory, "report.json"))
	if err != nil {
		return fmt.Errorf("read candidate WAL-G S3 latest report: %w", err)
	}
	pitr, err := report.ReadJSONFile(filepath.Join(cell.RunDirectory, "pitr-report.json"))
	if err != nil {
		return fmt.Errorf("read candidate WAL-G S3 timestamp report: %w", err)
	}
	backupName := strings.TrimPrefix(latest.Backup.ID, "wal-g:")
	if backupName == latest.Backup.ID || backupName == "" || pitr.Backup.ID != latest.Backup.ID ||
		catalog[0]["backup_name"] != backupName {
		return fmt.Errorf("candidate WAL-G S3 catalog does not bind both reports to the selected backup")
	}
	if pitr.RecoveryTarget.Type != model.RecoveryTargetTimestamp ||
		pitr.RecoveryTarget.Value != state["timestamp_recovery_target"] {
		return fmt.Errorf("candidate WAL-G S3 source target does not match the timestamp report")
	}

	summaryPayload, err := readBoundedRegularFile(filepath.Join(cell.RunDirectory, "object-storage-summary.json"))
	if err != nil {
		return fmt.Errorf("read candidate WAL-G S3 object summary: %w", err)
	}
	var summary struct {
		Prefix     string `json:"prefix"`
		Size       int64  `json:"size"`
		Objects    int    `json:"objects"`
		Status     string `json:"status"`
		IsVersions bool   `json:"isVersions"`
	}
	if err := jsonutil.DecodeOneStrict(summaryPayload, &summary); err != nil {
		return fmt.Errorf("decode candidate WAL-G S3 object summary: %w", err)
	}
	if summary.Prefix != "pgdrill-walg" || summary.Status != "success" || summary.Objects < 2 || summary.Size <= 0 || summary.IsVersions {
		return fmt.Errorf("candidate WAL-G S3 object summary is inconsistent")
	}

	objectsPayload, err := readBoundedRegularFile(filepath.Join(cell.RunDirectory, "object-storage.jsonl"))
	if err != nil {
		return fmt.Errorf("read candidate WAL-G S3 object inventory: %w", err)
	}
	type objectRecord struct {
		Status         string `json:"status"`
		Type           string `json:"type"`
		LastModified   string `json:"lastModified"`
		Size           int64  `json:"size"`
		Key            string `json:"key"`
		ETag           string `json:"etag"`
		URL            string `json:"url"`
		VersionOrdinal int    `json:"versionOrdinal"`
		StorageClass   string `json:"storageClass"`
	}
	scanner := bufio.NewScanner(bytes.NewReader(objectsPayload))
	scanner.Buffer(make([]byte, 64<<10), maxNativeEvidenceFileBytes)
	objectCount := 0
	objectBytes := int64(0)
	baseBackup := false
	sentinelWAL := false
	postTargetWAL := false
	objectKeys := make(map[string]struct{})
	for scanner.Scan() {
		var object objectRecord
		if err := jsonutil.DecodeOneStrict(scanner.Bytes(), &object); err != nil {
			return fmt.Errorf("decode candidate WAL-G S3 object inventory line %d: %w", objectCount+1, err)
		}
		if object.Status != "success" || object.Type != "file" || object.Size <= 0 || object.Key == "" ||
			object.ETag == "" || object.URL != "http://minio:9000/pgdrill-walg/" ||
			object.VersionOrdinal != 1 || object.StorageClass != "STANDARD" {
			return fmt.Errorf("candidate WAL-G S3 object inventory line %d is inconsistent", objectCount+1)
		}
		modifiedAt, err := time.Parse(time.RFC3339Nano, object.LastModified)
		if err != nil {
			return fmt.Errorf("candidate WAL-G S3 object inventory line %d has invalid timestamp", objectCount+1)
		}
		if modifiedAt.Before(campaignStartedAt) || modifiedAt.After(campaignFinishedAt) {
			return fmt.Errorf("candidate WAL-G S3 object inventory line %d is outside campaign time bounds", objectCount+1)
		}
		if _, exists := objectKeys[object.Key]; exists {
			return fmt.Errorf("candidate WAL-G S3 object inventory duplicates %q", object.Key)
		}
		objectKeys[object.Key] = struct{}{}
		objectCount++
		objectBytes += object.Size
		baseBackup = baseBackup || strings.HasPrefix(
			object.Key,
			"integration/basebackups_005/base_"+strings.TrimPrefix(backupName, "base_")+"/",
		)
		sentinelWAL = sentinelWAL ||
			(strings.HasPrefix(object.Key, "integration/wal_005/") && strings.Contains(object.Key, state["sentinel_wal"]))
		postTargetWAL = postTargetWAL ||
			(strings.HasPrefix(object.Key, "integration/wal_005/") && strings.Contains(object.Key, state["post_target_wal"]))
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("scan candidate WAL-G S3 object inventory: %w", err)
	}
	if objectCount != summary.Objects || objectBytes != summary.Size || !baseBackup || !sentinelWAL || !postTargetWAL {
		return fmt.Errorf("candidate WAL-G S3 object inventory does not match its summary and recovery boundary")
	}
	return validateNativeWALGRecovery(NativeCampaignCell{
		NativeMatrixCell: NativeMatrixCell{ID: cell.ID, Provider: "walg"},
		RunDirectory:     cell.RunDirectory,
	}, version, commit)
}

func validateSupplementalCNPGPlugin(cell SupplementalCampaignCell) ([]byte, error) {
	statePayload, err := readBoundedRegularFile(filepath.Join(cell.RunDirectory, "source-state.txt"))
	if err != nil {
		return nil, fmt.Errorf("read candidate CNPG source state: %w", err)
	}
	state, err := parseKeyValuePayload(statePayload)
	if err != nil {
		return nil, fmt.Errorf("parse candidate CNPG source state: %w", err)
	}
	if state["source_rows"] != "101" || state["backup_phase"] != "completed" ||
		state["backup_method"] != "plugin" || state["backup_id"] == "" ||
		!walSegmentPattern.MatchString(state["sentinel_wal"]) {
		return nil, fmt.Errorf("candidate CNPG source state is inconsistent")
	}
	for _, key := range []string{"source_image_id", "operator_image_id", "plugin_image_id", "source_sidecar_image_id"} {
		if !isSHA256ImageIdentity(state[key]) {
			return nil, fmt.Errorf("candidate CNPG source state %s is not a SHA-256 image identity", key)
		}
	}

	result, err := report.ReadJSONFile(filepath.Join(cell.RunDirectory, "report.json"))
	if err != nil {
		return nil, fmt.Errorf("read candidate CNPG report: %w", err)
	}
	if result.Backup.Metadata["cnpg_backup_id"] != state["backup_id"] {
		return nil, fmt.Errorf("candidate CNPG source backup ID does not match the drill report")
	}
	if result.Backup.Metadata["cnpg_plugin_version"] != candidateCNPGPluginVersion {
		return nil, fmt.Errorf("candidate CNPG report does not identify Barman Cloud Plugin %s", candidateCNPGPluginVersion)
	}
	for _, name := range []string{"pg_isready", "post_backup_wal_replayed", "structural_amcheck", "schema_dump"} {
		if !passedCheckWithEvidence(result.Checks, name) {
			return nil, fmt.Errorf("candidate CNPG report has no passed %s check with evidence", name)
		}
	}
	cleanupCheckpoint := false
	for _, checkpoint := range result.Operations {
		if checkpoint.Operation.Stage == model.DrillStageTargetCleanup &&
			checkpoint.State == model.OperationStateSucceeded {
			cleanupCheckpoint = true
			break
		}
	}
	if !cleanupCheckpoint || result.PolicyEvaluation == nil {
		return nil, fmt.Errorf("candidate CNPG report does not prove owned cleanup")
	}
	cleanupVerdict := false
	for _, verdict := range result.PolicyEvaluation.Verdicts {
		if verdict.Assertion == model.PolicyAssertionCleanup && verdict.Required &&
			verdict.Status == model.PolicyVerdictPassed {
			cleanupVerdict = true
			break
		}
	}
	if !cleanupVerdict {
		return nil, fmt.Errorf("candidate CNPG report has no passed required cleanup verdict")
	}

	artifactPayload, err := readBoundedRegularFile(filepath.Join(cell.RunDirectory, "artifact-verify.json"))
	if err != nil {
		return nil, fmt.Errorf("read candidate CNPG artifact verification: %w", err)
	}
	var artifactVerification artifact.VerificationResult
	if err := jsonutil.DecodeOneStrict(artifactPayload, &artifactVerification); err != nil {
		return nil, fmt.Errorf("decode candidate CNPG artifact verification: %w", err)
	}
	if err := artifactVerification.Validate(); err != nil {
		return nil, fmt.Errorf("validate candidate CNPG artifact verification: %w", err)
	}
	if artifactVerification.MigrationRequired || artifactVerification.MaintenanceRequired ||
		artifactVerification.Blobs != 1 || artifactVerification.ReferencedBlobs != 1 ||
		artifactVerification.UnreferencedBlobs != 0 || artifactVerification.ForeignReferences != 0 {
		return nil, fmt.Errorf("candidate CNPG artifact verification is not clean and fully referenced")
	}

	historyPayload, err := readBoundedRegularFile(filepath.Join(cell.RunDirectory, "history-verify.json"))
	if err != nil {
		return nil, fmt.Errorf("read candidate CNPG history verification: %w", err)
	}
	var historyVerification history.VerificationResult
	if err := jsonutil.DecodeOneStrict(historyPayload, &historyVerification); err != nil {
		return nil, fmt.Errorf("decode candidate CNPG history verification: %w", err)
	}
	if err := historyVerification.Validate(); err != nil {
		return nil, fmt.Errorf("validate candidate CNPG history verification: %w", err)
	}
	if historyVerification.MigrationRequired || historyVerification.MaintenanceRequired ||
		historyVerification.Runs != 1 || historyVerification.Attempts != 1 ||
		historyVerification.TerminalReports != 1 || historyVerification.IncompleteAttempts != 0 ||
		historyVerification.ArtifactReferences != 1 {
		return nil, fmt.Errorf("candidate CNPG history verification is not a clean terminal attempt")
	}

	if len(result.Artifacts) != 1 {
		return nil, fmt.Errorf("candidate CNPG report must retain exactly one recovery manifest")
	}
	ref := result.Artifacts[0]
	if err := ref.Validate(); err != nil {
		return nil, fmt.Errorf("validate candidate CNPG recovery manifest reference: %w", err)
	}
	if ref.MediaType != "application/yaml" || ref.RedactionState != model.ArtifactRedactionNotRequired {
		return nil, fmt.Errorf("candidate CNPG recovery manifest classification is invalid")
	}
	if artifactVerification.BlobBytes != ref.SizeBytes {
		return nil, fmt.Errorf("candidate CNPG artifact verification does not match the recovery manifest reference")
	}
	if err := artifactVerification.ValidateReferences([]model.ArtifactRef{ref}); err != nil {
		return nil, fmt.Errorf("candidate CNPG artifact verification references: %w", err)
	}
	manifestPath, err := safeSupplementalFile(cell.RunDirectory, ref.URI)
	if err != nil {
		return nil, fmt.Errorf("resolve candidate CNPG recovery manifest: %w", err)
	}
	manifest, err := readBoundedRegularFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("read candidate CNPG recovery manifest: %w", err)
	}
	digest := sha256.Sum256(manifest)
	if ref.ID != "sha256:"+hex.EncodeToString(digest[:]) || ref.SizeBytes != int64(len(manifest)) {
		return nil, fmt.Errorf("candidate CNPG recovery manifest does not match its durable reference")
	}
	if err := validateSupplementalCNPGManifest(manifest, result, cell.PostgreSQLVersion); err != nil {
		return nil, err
	}
	if err := validateChecksummedFiles(cell.RunDirectory, []string{filepath.ToSlash(ref.URI)}); err != nil {
		return nil, fmt.Errorf("validate candidate CNPG recovery manifest checksum: %w", err)
	}
	return manifest, nil
}

func isSHA256ImageIdentity(value string) bool {
	if digest, found := strings.CutPrefix(value, "sha256:"); found {
		return sha256Pattern.MatchString(digest)
	}
	const separator = "@sha256:"
	index := strings.LastIndex(value, separator)
	return index > 0 && sha256Pattern.MatchString(value[index+len(separator):])
}

func validateSupplementalCNPGManifest(
	manifest []byte,
	result model.DrillResult,
	postgresqlVersion string,
) error {
	var document struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string `yaml:"kind"`
		Metadata   struct {
			Name        string            `yaml:"name"`
			Namespace   string            `yaml:"namespace"`
			Labels      map[string]string `yaml:"labels"`
			Annotations map[string]string `yaml:"annotations"`
		} `yaml:"metadata"`
		Spec struct {
			ImageName string `yaml:"imageName"`
			Instances int    `yaml:"instances"`
			Bootstrap struct {
				Recovery struct {
					Source         string `yaml:"source"`
					RecoveryTarget struct {
						BackupID string `yaml:"backupID"`
					} `yaml:"recoveryTarget"`
				} `yaml:"recovery"`
			} `yaml:"bootstrap"`
			ExternalClusters []struct {
				Name   string `yaml:"name"`
				Plugin struct {
					Name       string            `yaml:"name"`
					Parameters map[string]string `yaml:"parameters"`
				} `yaml:"plugin"`
			} `yaml:"externalClusters"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(manifest, &document); err != nil {
		return fmt.Errorf("decode candidate CNPG recovery manifest: %w", err)
	}
	metadata := result.Backup.Metadata
	contractID := document.Metadata.Annotations["pgdrill.io/recovery-contract-sha256"]
	if document.APIVersion != "postgresql.cnpg.io/v1" || document.Kind != "Cluster" ||
		document.Metadata.Name != metadata["cnpg_verify_cluster"] ||
		document.Metadata.Namespace != "pgdrill-cnpg" ||
		document.Metadata.Labels["app.kubernetes.io/managed-by"] != "pgdrill" ||
		document.Metadata.Labels["pgdrill.io/ownership-id"] == "" ||
		document.Metadata.Labels["pgdrill.io/drill-id"] == "" ||
		document.Metadata.Labels["pgdrill.io/source-cluster"] != metadata["cnpg_source_cluster"] ||
		!strings.HasPrefix(contractID, "sha256:") ||
		!sha256Pattern.MatchString(strings.TrimPrefix(contractID, "sha256:")) ||
		document.Spec.Instances != 1 || !strings.Contains(document.Spec.ImageName, ":"+postgresqlVersion+"-") ||
		document.Spec.Bootstrap.Recovery.Source != metadata["cnpg_source_cluster"] ||
		document.Spec.Bootstrap.Recovery.RecoveryTarget.BackupID != metadata["cnpg_backup_id"] ||
		len(document.Spec.ExternalClusters) != 1 {
		return fmt.Errorf("candidate CNPG recovery manifest does not match the retained drill identity")
	}
	external := document.Spec.ExternalClusters[0]
	if external.Name != metadata["cnpg_source_cluster"] ||
		external.Plugin.Name != metadata["cnpg_plugin"] ||
		external.Plugin.Parameters["barmanObjectName"] != metadata["cnpg_plugin_object_store"] ||
		external.Plugin.Parameters["serverName"] != metadata["cnpg_plugin_server"] {
		return fmt.Errorf("candidate CNPG recovery manifest does not match the retained plugin source")
	}
	return nil
}

func passedCheckWithEvidence(checks []model.Check, name string) bool {
	for _, check := range checks {
		if check.Name == name && check.Status == model.CheckStatusPassed && len(check.EvidenceIDs) > 0 {
			return true
		}
	}
	return false
}

func validateSupplementalCampaignSummary(
	payload []byte,
	definition []SupplementalMatrixCell,
) ([]string, error) {
	reader := csv.NewReader(bytes.NewReader(payload))
	reader.Comma = '\t'
	reader.FieldsPerRecord = 11
	records, err := reader.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse candidate evidence summary: %w", err)
	}
	wantHeader := []string{
		"cell_id", "component", "implementation", "implementation_version",
		"postgresql_version", "scenario", "status", "exit_code",
		"duration_seconds", "run_dir", "log",
	}
	if len(records) != len(definition)+1 || !equalStrings(records[0], wantHeader) {
		return nil, fmt.Errorf("candidate evidence summary shape does not match its definition")
	}
	runReferences := make([]string, 0, len(definition))
	for index, cell := range definition {
		record := records[index+1]
		want := []string{
			cell.ID,
			string(cell.Component),
			cell.Implementation,
			cell.ImplementationVersion,
			cell.PostgreSQLVersion,
			cell.Scenario,
		}
		if !equalStrings(record[:6], want) {
			return nil, fmt.Errorf("candidate evidence summary row %d does not match definition cell %q", index+2, cell.ID)
		}
		if record[6] != "pass" || record[7] != "0" {
			return nil, fmt.Errorf("candidate evidence cell %q did not pass", cell.ID)
		}
		if _, err := strconv.ParseUint(record[8], 10, 64); err != nil {
			return nil, fmt.Errorf("candidate evidence cell %q duration is invalid", cell.ID)
		}
		if record[10] != "logs/"+cell.ID+".log" {
			return nil, fmt.Errorf("candidate evidence cell %q log reference is invalid", cell.ID)
		}
		if !safeRelativeEvidencePath(record[9]) || !strings.HasPrefix(record[9], "components/") {
			return nil, fmt.Errorf("candidate evidence cell %q run directory is invalid", cell.ID)
		}
		runReferences = append(runReferences, record[9])
	}
	return runReferences, nil
}

func supplementalRequiredFiles(scenario string) []string {
	common := []string{"checksums.txt", "report.json", "runtime.txt", "source-state.txt"}
	switch scenario {
	case SupplementalScenarioWALGS3:
		return append(common,
			"killed-report.json",
			"object-storage-summary.json",
			"object-storage.jsonl",
			"pitr-report.json",
			"recovery-plan.json",
			"recovery-result.json",
		)
	case SupplementalScenarioCNPGPlugin:
		return append(common, "artifact-verify.json", "history-verify.json")
	default:
		return common
	}
}

func validateChecksummedFiles(root string, names []string) error {
	checksumsPayload, err := readBoundedRegularFile(filepath.Join(root, "checksums.txt"))
	if err != nil {
		return fmt.Errorf("read checksums.txt: %w", err)
	}
	checksums := make(map[string]string)
	scanner := bufio.NewScanner(bytes.NewReader(checksumsPayload))
	for lineNumber := 1; scanner.Scan(); lineNumber++ {
		line := scanner.Text()
		if len(line) < 68 || line[64:68] != "  ./" || !sha256Pattern.MatchString(line[:64]) {
			return fmt.Errorf("checksums.txt line %d is invalid", lineNumber)
		}
		name := line[68:]
		if !safeRelativeEvidencePath(name) {
			return fmt.Errorf("checksums.txt line %d path is unsafe", lineNumber)
		}
		if _, exists := checksums[name]; exists {
			return fmt.Errorf("checksums.txt line %d duplicates %q", lineNumber, name)
		}
		checksums[name] = line[:64]
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read checksums.txt: %w", err)
	}
	for _, name := range names {
		if name == "checksums.txt" {
			continue
		}
		name = filepath.ToSlash(name)
		expected := checksums[name]
		if expected == "" {
			return fmt.Errorf("checksums.txt has no digest for %q", name)
		}
		path, err := safeSupplementalFile(root, name)
		if err != nil {
			return err
		}
		payload, err := readBoundedRegularFile(path)
		if err != nil {
			return err
		}
		digest := sha256.Sum256(payload)
		if hex.EncodeToString(digest[:]) != expected {
			return fmt.Errorf("checksum mismatch for %q", name)
		}
	}
	return nil
}

func validateSupplementalArtifactManifest(root string) error {
	checksumsPayload, err := readBoundedRegularFile(filepath.Join(root, "checksums.txt"))
	if err != nil {
		return fmt.Errorf("read campaign checksums.txt: %w", err)
	}
	checksums := make(map[string]string)
	scanner := bufio.NewScanner(bytes.NewReader(checksumsPayload))
	for lineNumber := 1; scanner.Scan(); lineNumber++ {
		line := scanner.Text()
		if len(line) < 68 || line[64:68] != "  ./" || !sha256Pattern.MatchString(line[:64]) {
			return fmt.Errorf("campaign checksums.txt line %d is invalid", lineNumber)
		}
		name := line[68:]
		if !safeRelativeEvidencePath(name) {
			return fmt.Errorf("campaign checksums.txt line %d path is unsafe", lineNumber)
		}
		if _, exists := checksums[name]; exists {
			return fmt.Errorf("campaign checksums.txt line %d duplicates %q", lineNumber, name)
		}
		if len(checksums) >= maxSupplementalArtifactFiles {
			return fmt.Errorf("campaign artifact contains more than %d checksummed files", maxSupplementalArtifactFiles)
		}
		checksums[name] = line[:64]
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read campaign checksums.txt: %w", err)
	}
	if len(checksums) == 0 {
		return fmt.Errorf("campaign checksums.txt is empty")
	}

	var totalBytes int64
	for name, expected := range checksums {
		path, err := safeSupplementalFile(root, name)
		if err != nil {
			return fmt.Errorf("resolve checksummed campaign file %q: %w", name, err)
		}
		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("stat checksummed campaign file %q: %w", name, err)
		}
		if info.Size() > maxSupplementalArtifactFileBytes {
			return fmt.Errorf("campaign file %q exceeds %d bytes", name, maxSupplementalArtifactFileBytes)
		}
		totalBytes += info.Size()
		if totalBytes > maxSupplementalArtifactBytes {
			return fmt.Errorf("campaign artifact exceeds %d bytes", maxSupplementalArtifactBytes)
		}
		file, err := os.Open(path)
		if err != nil {
			return fmt.Errorf("open checksummed campaign file %q: %w", name, err)
		}
		digest := sha256.New()
		_, copyErr := io.Copy(digest, file)
		closeErr := file.Close()
		if copyErr != nil {
			return fmt.Errorf("hash checksummed campaign file %q: %w", name, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close checksummed campaign file %q: %w", name, closeErr)
		}
		if hex.EncodeToString(digest.Sum(nil)) != expected {
			return fmt.Errorf("campaign checksum mismatch for %q", name)
		}
	}

	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("campaign artifact contains a symlink: %s", path)
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type().IsRegular() && entry.Name() == "checksums.txt" {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("campaign artifact contains a non-regular file: %s", path)
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		reference := filepath.ToSlash(relative)
		if _, exists := checksums[reference]; !exists {
			return fmt.Errorf("campaign checksums.txt has no digest for %q", reference)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return nil
}

func safeRelativeEvidencePath(value string) bool {
	if value == "" || strings.Contains(value, `\`) || filepath.IsAbs(value) {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(value)))
	return clean == value && clean != "." && clean != ".." && !strings.HasPrefix(clean, "../")
}

func safeSupplementalDirectory(root, reference string) (string, error) {
	path, err := safeSupplementalPath(root, reference)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("path is not a directory")
	}
	return path, nil
}

func safeSupplementalFile(root, reference string) (string, error) {
	path, err := safeSupplementalPath(root, reference)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("path is not a regular file")
	}
	return path, nil
}

func safeSupplementalPath(root, reference string) (string, error) {
	if !safeRelativeEvidencePath(reference) {
		return "", fmt.Errorf("path %q is unsafe", reference)
	}
	current := root
	for _, element := range strings.Split(reference, "/") {
		current = filepath.Join(current, element)
		info, err := os.Lstat(current)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("path %q contains a symlink", reference)
		}
	}
	return current, nil
}

func validateCandidateEvidenceSourceIdentity(runURL, artifactName, platform string) error {
	artifactNameParts := candidateEvidenceArtifactNamePattern.FindStringSubmatch(artifactName)
	if len(artifactNameParts) != 4 {
		return fmt.Errorf("candidate evidence artifact name %q is invalid", artifactName)
	}
	if "linux/"+artifactNameParts[3] != platform {
		return fmt.Errorf("candidate evidence artifact architecture does not match campaign platform %q", platform)
	}
	parsed, err := url.ParseRequestURI(runURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host != "github.com" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("candidate evidence run URL %q is invalid", runURL)
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) != 5 || parts[0] != "r314tive" || parts[1] != "pgdrill-public" ||
		parts[2] != "actions" || parts[3] != "runs" || parts[4] != artifactNameParts[1] {
		return fmt.Errorf("candidate evidence run URL %q does not match artifact %q", runURL, artifactName)
	}
	return nil
}

func supplementalEvidenceLimitations(
	scenario string,
	target model.RecoveryTargetType,
) []string {
	publication := "The pgdrill candidate archive was checksummed but was not a published or signed release asset."
	switch scenario {
	case SupplementalScenarioWALGS3:
		boundary := "Only latest recovery from one full backup with post-backup WAL replay was exercised."
		if target == model.RecoveryTargetTimestamp {
			boundary = "Only one full backup and one inclusive timestamp boundary on timeline 1 were exercised."
		}
		return []string{
			"One disposable single-node MinIO observation does not establish compatibility with Amazon S3, Yandex Object Storage, or another S3 implementation.",
			boundary,
			"TLS, encryption, IAM or workload identity, network failures, incremental backups, and production RTO remain untested.",
			publication,
		}
	case SupplementalScenarioCNPGPlugin:
		return []string{
			"One GitHub-hosted Linux amd64 KinD and MinIO observation does not establish production Kubernetes support or an RTO guarantee.",
			"Only latest recovery from one Barman Cloud Plugin backup with post-backup WAL replay was exercised.",
			"Other PostgreSQL, CNPG, plugin, cert-manager, storage-class, object-store, PITR, and failure-mode combinations remain unvalidated.",
			publication,
			"Barman Cloud Plugin recovery does not validate the native Barman CLI adapter.",
		}
	default:
		return []string{"Unsupported candidate evidence scenario."}
	}
}

func renderSupplementalEvidenceREADME(
	campaign SupplementalCampaign,
	runURL string,
	artifactName string,
) string {
	var output strings.Builder
	fmt.Fprintf(&output, "# Candidate supplemental evidence / %s / %s\n\n", campaign.Version, campaign.Platform)
	output.WriteString("## Validated Scope\n\n")
	fmt.Fprintf(
		&output,
		"On %s, GitHub Actions run [%s](%s) completed the WAL-G S3-compatible and CNPG Barman Cloud Plugin cells from clean commit `%s`. The retained source artifact was `%s`.\n\n",
		campaign.ObservedAt,
		campaign.Commit[:12],
		runURL,
		campaign.Commit,
		artifactName,
	)
	output.WriteString("The WAL-G cell used a disposable MinIO repository, proved base-backup and archived-WAL objects, latest recovery, inclusive timestamp PITR, post-backup WAL replay, required probes and policy, owned cleanup, killed-attempt reconciliation, and a clean retry. The CNPG cell used CNPG 1.29.2 with Barman Cloud Plugin 0.13.0, recovered an exact backup through the plugin, replayed post-backup WAL, passed readiness and SQL/structural/schema probes, verified history and artifact stores, and removed the owned recovery cluster and PVC.\n\n")
	output.WriteString("Retained files are bounded reports, runtime and source identities, object summaries, recovery records, store-verification summaries, the generated CNPG recovery manifest, source checksums, and this note. Raw repositories, databases, container layers, credentials, Kubernetes logs, and private history stores are excluded. `SHA256SUMS` covers every other retained file.\n\n")
	output.WriteString("These are exact functional observations on one disposable GitHub-hosted Linux runner. They do not establish production scale or RTO, every S3 implementation or Kubernetes distribution, customer readiness, or compatibility between exact version points. The candidate archive was not a published or signed release asset.\n")
	return output.String()
}
