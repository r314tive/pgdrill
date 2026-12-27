package release

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/jsonutil"
)

const (
	ociIndexMediaType        = "application/vnd.oci.image.index.v1+json"
	ociManifestMediaType     = "application/vnd.oci.image.manifest.v1+json"
	ociConfigMediaType       = "application/vnd.oci.image.config.v1+json"
	inTotoMediaType          = "application/vnd.in-toto+json"
	attestationReference     = "attestation-manifest"
	spdxPredicateType        = "https://spdx.dev/Document"
	provenancePredicateV02   = "https://slsa.dev/provenance/v0.2"
	provenancePredicateV1    = "https://slsa.dev/provenance/v1"
	inTotoStatementTypeV01   = "https://in-toto.io/Statement/v0.1"
	inTotoStatementTypeV1    = "https://in-toto.io/Statement/v1"
	containerBinaryPath      = "usr/local/bin/pgdrill"
	containerUser            = "65532:65532"
	containerWorkingDir      = "/tmp"
	containerBaseName        = "docker.io/library/debian:bookworm-slim"
	containerBaseDigest      = "sha256:7b140f374b289a7c2befc338f42ebe6441b7ea838a042bbd5acbfca6ec875818"
	maxOCIArchiveBytes       = 512 << 20
	maxOCIFileBytes          = 128 << 20
	maxOCIArchiveEntries     = 10_000
	maxOCILayerBytes         = 512 << 20
	maxOCILayerEntries       = 100_000
	maxReleaseArchiveBytes   = 256 << 20
	maxReleaseExpandedBytes  = 512 << 20
	maxReleaseArchiveEntries = 10_000
)

type OCIOptions struct {
	ArchivePath string
	DistDir     string
	Version     string
	Commit      string
	Date        string
	Platforms   []Target
}

type OCIResult struct {
	IndexDigest     string
	Platforms       []string
	ManifestDigests map[string]string
}

type ociDescriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Platform    *ociPlatform      `json:"platform,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type ociPlatform struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	Variant      string `json:"variant,omitempty"`
}

type ociIndex struct {
	SchemaVersion int             `json:"schemaVersion"`
	MediaType     string          `json:"mediaType"`
	Manifests     []ociDescriptor `json:"manifests"`
}

type ociManifest struct {
	SchemaVersion int             `json:"schemaVersion"`
	MediaType     string          `json:"mediaType"`
	Config        ociDescriptor   `json:"config"`
	Layers        []ociDescriptor `json:"layers"`
}

type ociImageConfig struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	Config       struct {
		User       string            `json:"User"`
		Env        []string          `json:"Env"`
		Entrypoint []string          `json:"Entrypoint"`
		WorkingDir string            `json:"WorkingDir"`
		StopSignal string            `json:"StopSignal"`
		Labels     map[string]string `json:"Labels"`
	} `json:"config"`
}

type inTotoStatement struct {
	Type          string          `json:"_type"`
	PredicateType string          `json:"predicateType"`
	Predicate     json.RawMessage `json:"predicate"`
	Subject       []struct {
		Digest map[string]string `json:"digest"`
	} `json:"subject"`
}

type spdxPredicate struct {
	SPDXID            string `json:"SPDXID"`
	Name              string `json:"name"`
	SPDXVersion       string `json:"spdxVersion"`
	DataLicense       string `json:"dataLicense"`
	DocumentNamespace string `json:"documentNamespace"`
	CreationInfo      struct {
		Created  string   `json:"created"`
		Creators []string `json:"creators"`
	} `json:"creationInfo"`
	Packages []struct {
		SPDXID string `json:"SPDXID"`
		Name   string `json:"name"`
	} `json:"packages"`
	Relationships []struct {
		SPDXElementID      string `json:"spdxElementId"`
		RelationshipType   string `json:"relationshipType"`
		RelatedSPDXElement string `json:"relatedSpdxElement"`
	} `json:"relationships"`
}

type slsaProvenanceV1 struct {
	BuildDefinition struct {
		BuildType            string               `json:"buildType"`
		ExternalParameters   json.RawMessage      `json:"externalParameters"`
		InternalParameters   json.RawMessage      `json:"internalParameters"`
		ResolvedDependencies []provenanceMaterial `json:"resolvedDependencies"`
	} `json:"buildDefinition"`
	RunDetails struct {
		Builder struct {
			ID *string `json:"id"`
		} `json:"builder"`
		Metadata struct {
			InvocationID string `json:"invocationId"`
			StartedOn    string `json:"startedOn"`
			FinishedOn   string `json:"finishedOn"`
		} `json:"metadata"`
	} `json:"runDetails"`
}

type slsaProvenanceV02 struct {
	Builder struct {
		ID *string `json:"id"`
	} `json:"builder"`
	BuildType  string          `json:"buildType"`
	Invocation json.RawMessage `json:"invocation"`
	Metadata   struct {
		BuildStartedOn  string `json:"buildStartedOn"`
		BuildFinishedOn string `json:"buildFinishedOn"`
	} `json:"metadata"`
	Materials []provenanceMaterial `json:"materials"`
}

type provenanceMaterial struct {
	URI    string            `json:"uri"`
	Digest map[string]string `json:"digest"`
}

type releaseArchiveLimits struct {
	compressedBytes int64
	expandedBytes   int64
	aggregateBytes  int64
	entries         int
	entryBytes      int64
}

type ociLayerBinaryState struct {
	Binary  []byte
	Mode    os.FileMode
	Found   bool
	Removed bool
}

func VerifyOCIArchive(opts OCIOptions) (OCIResult, error) {
	validated, expectedDate, err := validateOCIOptions(opts)
	if err != nil {
		return OCIResult{}, err
	}
	opts = validated

	files, err := readOCIArchive(opts.ArchivePath)
	if err != nil {
		return OCIResult{}, err
	}
	if err := validateOCILayout(files); err != nil {
		return OCIResult{}, err
	}

	var root ociIndex
	if err := decodeOCIJSON(files["index.json"], "OCI root index", &root); err != nil {
		return OCIResult{}, err
	}
	leaves, indexDigest, err := collectOCILeaves(files, root, 0, map[string]bool{})
	if err != nil {
		return OCIResult{}, err
	}
	if indexDigest == "" {
		sum := sha256.Sum256(files["index.json"])
		indexDigest = "sha256:" + hex.EncodeToString(sum[:])
	}

	images := make(map[string]ociDescriptor, len(opts.Platforms))
	attestations := make(map[string]ociDescriptor, len(opts.Platforms))
	for _, descriptor := range leaves {
		switch {
		case descriptor.Platform != nil &&
			descriptor.Platform.OS == "linux" &&
			(descriptor.Platform.Architecture == "amd64" ||
				descriptor.Platform.Architecture == "arm64"):
			key := descriptor.Platform.OS + "/" + descriptor.Platform.Architecture
			if _, exists := images[key]; exists {
				return OCIResult{}, fmt.Errorf("OCI index contains duplicate platform %s", key)
			}
			images[key] = descriptor
		case descriptor.Platform != nil &&
			descriptor.Platform.OS == "unknown" &&
			descriptor.Platform.Architecture == "unknown" &&
			descriptor.Annotations["vnd.docker.reference.type"] == attestationReference:
			subject := descriptor.Annotations["vnd.docker.reference.digest"]
			if !canonicalSHA256(subject) {
				return OCIResult{}, fmt.Errorf("OCI attestation has invalid subject digest %q", subject)
			}
			if _, exists := attestations[subject]; exists {
				return OCIResult{}, fmt.Errorf("OCI index contains duplicate attestation for %s", subject)
			}
			attestations[subject] = descriptor
		default:
			return OCIResult{}, fmt.Errorf(
				"OCI index contains unsupported leaf descriptor %s for platform %s",
				descriptor.Digest,
				platformName(descriptor.Platform),
			)
		}
	}

	expectedPlatforms := make(map[string]struct{}, len(opts.Platforms))
	for _, platform := range opts.Platforms {
		expectedPlatforms[platform.String()] = struct{}{}
	}
	if len(images) != len(expectedPlatforms) {
		return OCIResult{}, fmt.Errorf(
			"OCI image platform count = %d, want %d",
			len(images),
			len(expectedPlatforms),
		)
	}

	platforms := make([]string, 0, len(expectedPlatforms))
	manifestDigests := make(map[string]string, len(expectedPlatforms))
	for platform := range expectedPlatforms {
		descriptor, ok := images[platform]
		if !ok {
			return OCIResult{}, fmt.Errorf("OCI image is missing platform %s", platform)
		}
		architecture := strings.TrimPrefix(platform, "linux/")
		if err := verifyOCIImage(
			files,
			descriptor,
			opts,
			expectedDate,
			architecture,
		); err != nil {
			return OCIResult{}, fmt.Errorf("verify OCI platform %s: %w", platform, err)
		}
		attestation, ok := attestations[descriptor.Digest]
		if !ok {
			return OCIResult{}, fmt.Errorf("OCI platform %s has no attestation manifest", platform)
		}
		if err := verifyOCIAttestation(
			files,
			attestation,
			descriptor.Digest,
			opts,
			expectedDate,
		); err != nil {
			return OCIResult{}, fmt.Errorf("verify OCI attestation for %s: %w", platform, err)
		}
		platforms = append(platforms, platform)
		manifestDigests[platform] = descriptor.Digest
	}
	if len(attestations) != len(expectedPlatforms) {
		return OCIResult{}, fmt.Errorf(
			"OCI attestation count = %d, want %d",
			len(attestations),
			len(expectedPlatforms),
		)
	}
	sort.Strings(platforms)
	return OCIResult{
		IndexDigest:     indexDigest,
		Platforms:       platforms,
		ManifestDigests: manifestDigests,
	}, nil
}

func validateOCIOptions(opts OCIOptions) (OCIOptions, time.Time, error) {
	if opts.ArchivePath == "" {
		return OCIOptions{}, time.Time{}, fmt.Errorf("OCI archive path is required")
	}
	if opts.DistDir == "" {
		opts.DistDir = filepath.Dir(opts.ArchivePath)
	}
	if err := ValidateVersion(opts.Version); err != nil {
		return OCIOptions{}, time.Time{}, err
	}
	if !isHex(opts.Commit) || (len(opts.Commit) != 40 && len(opts.Commit) != 64) {
		return OCIOptions{}, time.Time{}, fmt.Errorf(
			"OCI release commit must be a full 40- or 64-character hexadecimal Git object ID",
		)
	}
	releaseTime, err := time.Parse(time.RFC3339, opts.Date)
	if err != nil {
		return OCIOptions{}, time.Time{}, fmt.Errorf("OCI release date must be RFC3339: %w", err)
	}
	if len(opts.Platforms) == 0 {
		opts.Platforms = []Target{
			{OS: "linux", Arch: "amd64"},
			{OS: "linux", Arch: "arm64"},
		}
	}
	seen := make(map[string]struct{}, len(opts.Platforms))
	for _, platform := range opts.Platforms {
		if platform.OS != "linux" ||
			(platform.Arch != "amd64" && platform.Arch != "arm64") {
			return OCIOptions{}, time.Time{}, fmt.Errorf(
				"unsupported OCI platform %q",
				platform,
			)
		}
		if _, exists := seen[platform.String()]; exists {
			return OCIOptions{}, time.Time{}, fmt.Errorf(
				"duplicate OCI platform %q",
				platform,
			)
		}
		seen[platform.String()] = struct{}{}
	}
	return opts, releaseTime, nil
}

func readOCIArchive(archivePath string) (map[string][]byte, error) {
	file, err := os.Open(archivePath)
	if err != nil {
		return nil, fmt.Errorf("open OCI archive: %w", err)
	}
	defer file.Close()

	files := make(map[string][]byte)
	reader := tar.NewReader(file)
	var total int64
	for entries := 0; ; entries++ {
		if entries >= maxOCIArchiveEntries {
			return nil, fmt.Errorf("OCI archive exceeds %d entries", maxOCIArchiveEntries)
		}
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read OCI archive: %w", err)
		}
		rawName := header.Name
		if header.Typeflag == tar.TypeDir {
			rawName = strings.TrimSuffix(rawName, "/")
		}
		name := path.Clean(rawName)
		if name == "." || strings.HasPrefix(name, "/") ||
			name != rawName || strings.HasPrefix(name, "../") {
			return nil, fmt.Errorf("OCI archive has unsafe path %q", header.Name)
		}
		switch {
		case header.Typeflag == tar.TypeDir:
			continue
		case isRegularTarType(header.Typeflag):
		default:
			return nil, fmt.Errorf("OCI archive entry %q is not a regular file", name)
		}
		if header.Size < 0 || header.Size > maxOCIFileBytes {
			return nil, fmt.Errorf("OCI archive entry %q has invalid size %d", name, header.Size)
		}
		total += header.Size
		if total > maxOCIArchiveBytes {
			return nil, fmt.Errorf("OCI archive exceeds %d bytes", maxOCIArchiveBytes)
		}
		if _, exists := files[name]; exists {
			return nil, fmt.Errorf("OCI archive has duplicate entry %q", name)
		}
		data, err := io.ReadAll(io.LimitReader(reader, header.Size+1))
		if err != nil {
			return nil, fmt.Errorf("read OCI archive entry %q: %w", name, err)
		}
		if int64(len(data)) != header.Size {
			return nil, fmt.Errorf(
				"OCI archive entry %q size = %d, want %d",
				name,
				len(data),
				header.Size,
			)
		}
		files[name] = data
	}
	return files, nil
}

func validateOCILayout(files map[string][]byte) error {
	var layout struct {
		Version string `json:"imageLayoutVersion"`
	}
	if err := decodeOCIJSON(files["oci-layout"], "OCI layout", &layout); err != nil {
		return err
	}
	if layout.Version != "1.0.0" {
		return fmt.Errorf("OCI layout version = %q, want 1.0.0", layout.Version)
	}
	if len(files["index.json"]) == 0 {
		return fmt.Errorf("OCI archive has no index.json")
	}
	for name, data := range files {
		if !strings.HasPrefix(name, "blobs/sha256/") {
			continue
		}
		digest := strings.TrimPrefix(name, "blobs/sha256/")
		if len(digest) != 64 || !isHex(digest) || strings.ToLower(digest) != digest {
			return fmt.Errorf("OCI archive has invalid blob path %q", name)
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != digest {
			return fmt.Errorf("OCI blob %s content digest = %s", digest, got)
		}
	}
	return nil
}

func collectOCILeaves(
	files map[string][]byte,
	index ociIndex,
	depth int,
	visiting map[string]bool,
) ([]ociDescriptor, string, error) {
	if depth > 4 {
		return nil, "", fmt.Errorf("OCI index nesting exceeds four levels")
	}
	if index.SchemaVersion != 2 || index.MediaType != ociIndexMediaType {
		return nil, "", fmt.Errorf(
			"OCI index schema/media type = %d/%q",
			index.SchemaVersion,
			index.MediaType,
		)
	}
	if len(index.Manifests) == 0 {
		return nil, "", fmt.Errorf("OCI index has no manifests")
	}

	var manifestDescriptors []ociDescriptor
	var indexDescriptors []ociDescriptor
	for _, descriptor := range index.Manifests {
		switch descriptor.MediaType {
		case ociIndexMediaType:
			indexDescriptors = append(indexDescriptors, descriptor)
		case ociManifestMediaType:
			manifestDescriptors = append(manifestDescriptors, descriptor)
		default:
			return nil, "", fmt.Errorf(
				"OCI index descriptor %s has unsupported media type %q",
				descriptor.Digest,
				descriptor.MediaType,
			)
		}
	}
	if len(indexDescriptors) != 0 && len(manifestDescriptors) != 0 {
		return nil, "", fmt.Errorf("OCI index mixes nested indexes and manifests")
	}
	if len(manifestDescriptors) != 0 {
		for _, descriptor := range manifestDescriptors {
			if _, err := descriptorBlob(files, descriptor); err != nil {
				return nil, "", err
			}
		}
		return manifestDescriptors, "", nil
	}
	if len(indexDescriptors) != 1 {
		return nil, "", fmt.Errorf(
			"OCI index resolves %d nested image indexes, want exactly one",
			len(indexDescriptors),
		)
	}
	descriptor := indexDescriptors[0]
	data, err := descriptorBlob(files, descriptor)
	if err != nil {
		return nil, "", err
	}
	if visiting[descriptor.Digest] {
		return nil, "", fmt.Errorf("OCI index cycle at %s", descriptor.Digest)
	}
	visiting[descriptor.Digest] = true
	var nested ociIndex
	if err := decodeOCIJSON(data, "OCI nested index", &nested); err != nil {
		return nil, "", err
	}
	leaves, _, err := collectOCILeaves(files, nested, depth+1, visiting)
	delete(visiting, descriptor.Digest)
	if err != nil {
		return nil, "", err
	}
	return leaves, descriptor.Digest, nil
}

func verifyOCIImage(
	files map[string][]byte,
	descriptor ociDescriptor,
	opts OCIOptions,
	expectedDate time.Time,
	architecture string,
) error {
	manifestData, err := descriptorBlob(files, descriptor)
	if err != nil {
		return err
	}
	var manifest ociManifest
	if err := decodeOCIJSON(manifestData, "OCI image manifest", &manifest); err != nil {
		return err
	}
	if manifest.SchemaVersion != 2 || manifest.MediaType != ociManifestMediaType {
		return fmt.Errorf(
			"image manifest schema/media type = %d/%q",
			manifest.SchemaVersion,
			manifest.MediaType,
		)
	}
	if manifest.Config.MediaType != ociConfigMediaType {
		return fmt.Errorf("image config media type = %q", manifest.Config.MediaType)
	}
	configData, err := descriptorBlob(files, manifest.Config)
	if err != nil {
		return err
	}
	var config ociImageConfig
	if err := decodeOCIJSON(configData, "OCI image config", &config); err != nil {
		return err
	}
	if config.OS != "linux" || config.Architecture != architecture {
		return fmt.Errorf(
			"image config platform = %s/%s, want linux/%s",
			config.OS,
			config.Architecture,
			architecture,
		)
	}
	if config.Config.User != containerUser {
		return fmt.Errorf("image user = %q, want %q", config.Config.User, containerUser)
	}
	if config.Config.WorkingDir != containerWorkingDir {
		return fmt.Errorf(
			"image working directory = %q, want %q",
			config.Config.WorkingDir,
			containerWorkingDir,
		)
	}
	if !slices.Equal(config.Config.Entrypoint, []string{"/usr/local/bin/pgdrill"}) {
		return fmt.Errorf("image entrypoint = %#v", config.Config.Entrypoint)
	}
	if config.Config.StopSignal != "SIGTERM" {
		return fmt.Errorf("image stop signal = %q, want SIGTERM", config.Config.StopSignal)
	}
	if countExactString(config.Config.Env, "HOME=/tmp") != 1 {
		return fmt.Errorf("image environment must contain HOME=/tmp exactly once")
	}
	expectedLabels := map[string]string{
		"org.opencontainers.image.title":       "pgdrill",
		"org.opencontainers.image.version":     opts.Version,
		"org.opencontainers.image.revision":    opts.Commit,
		"org.opencontainers.image.created":     expectedDate.Format(time.RFC3339),
		"org.opencontainers.image.source":      "https://github.com/r314tive/pgdrill-public",
		"org.opencontainers.image.licenses":    "Apache-2.0",
		"org.opencontainers.image.base.name":   containerBaseName,
		"org.opencontainers.image.base.digest": containerBaseDigest,
	}
	for key, want := range expectedLabels {
		if got := config.Config.Labels[key]; got != want {
			return fmt.Errorf("image label %s = %q, want %q", key, got, want)
		}
	}

	wantBinary, err := readReleaseBinary(
		opts.DistDir,
		opts.Version,
		opts.Commit,
		expectedDate,
		architecture,
	)
	if err != nil {
		return err
	}
	var imageBinary []byte
	var imageMode os.FileMode
	for _, layer := range manifest.Layers {
		layerData, err := descriptorBlob(files, layer)
		if err != nil {
			return err
		}
		state, err := readBinaryFromLayer(layerData, layer.MediaType)
		if err != nil {
			return fmt.Errorf("read image layer %s: %w", layer.Digest, err)
		}
		if state.Removed {
			imageBinary = nil
			imageMode = 0
		}
		if state.Found {
			imageBinary = state.Binary
			imageMode = state.Mode
		}
	}
	if imageBinary == nil {
		return fmt.Errorf("image has no /%s", containerBinaryPath)
	}
	if imageMode.Perm() != 0o755 {
		return fmt.Errorf("image pgdrill mode = %04o, want 0755", imageMode.Perm())
	}
	if !bytes.Equal(imageBinary, wantBinary) {
		return fmt.Errorf("image pgdrill does not match the %s release archive", architecture)
	}
	return nil
}

func verifyOCIAttestation(
	files map[string][]byte,
	descriptor ociDescriptor,
	subjectDigest string,
	opts OCIOptions,
	expectedDate time.Time,
) error {
	data, err := descriptorBlob(files, descriptor)
	if err != nil {
		return err
	}
	var manifest ociManifest
	if err := decodeOCIJSON(data, "OCI attestation manifest", &manifest); err != nil {
		return err
	}
	if manifest.SchemaVersion != 2 || manifest.MediaType != ociManifestMediaType {
		return fmt.Errorf(
			"attestation manifest schema/media type = %d/%q",
			manifest.SchemaVersion,
			manifest.MediaType,
		)
	}
	if _, err := descriptorBlob(files, manifest.Config); err != nil {
		return fmt.Errorf("verify attestation config: %w", err)
	}
	seenSBOM := false
	seenProvenance := false
	for _, layer := range manifest.Layers {
		if layer.MediaType != inTotoMediaType {
			return fmt.Errorf("attestation layer %s has media type %q", layer.Digest, layer.MediaType)
		}
		predicate := layer.Annotations["in-toto.io/predicate-type"]
		statementData, err := descriptorBlob(files, layer)
		if err != nil {
			return err
		}
		var statement inTotoStatement
		if err := decodeOCIJSON(statementData, "in-toto statement", &statement); err != nil {
			return err
		}
		if statement.Type != inTotoStatementTypeV01 &&
			statement.Type != inTotoStatementTypeV1 {
			return fmt.Errorf("in-toto statement type = %q", statement.Type)
		}
		if statement.PredicateType != predicate {
			return fmt.Errorf(
				"attestation predicate annotation %q does not match statement %q",
				predicate,
				statement.PredicateType,
			)
		}
		if len(statement.Subject) != 1 ||
			statement.Subject[0].Digest["sha256"] != strings.TrimPrefix(subjectDigest, "sha256:") {
			return fmt.Errorf("attestation subject does not match %s", subjectDigest)
		}
		switch predicate {
		case spdxPredicateType:
			if seenSBOM {
				return fmt.Errorf("attestation manifest has duplicate SPDX SBOM predicates")
			}
			if err := validateSPDXPredicate(statement.Predicate); err != nil {
				return fmt.Errorf("validate SPDX SBOM predicate: %w", err)
			}
			seenSBOM = true
		case provenancePredicateV02, provenancePredicateV1:
			if seenProvenance {
				return fmt.Errorf("attestation manifest has duplicate SLSA provenance predicates")
			}
			if err := validateSLSAProvenancePredicate(predicate, statement.Predicate); err != nil {
				return fmt.Errorf("validate SLSA provenance predicate: %w", err)
			}
			if err := validateSLSAProvenanceIdentity(
				predicate,
				statement.Predicate,
				opts,
				expectedDate,
			); err != nil {
				return fmt.Errorf("validate SLSA provenance identity: %w", err)
			}
			seenProvenance = true
		default:
			return fmt.Errorf("attestation predicate type %q is unsupported", predicate)
		}
	}
	if !seenSBOM {
		return fmt.Errorf("attestation manifest has no SPDX SBOM predicate")
	}
	if !seenProvenance {
		return fmt.Errorf("attestation manifest has no SLSA provenance predicate")
	}
	return nil
}

func validateSPDXPredicate(data json.RawMessage) error {
	if err := requireNonEmptyJSONObject(data, "SPDX predicate"); err != nil {
		return err
	}
	var predicate spdxPredicate
	if err := decodeOCIJSON(data, "SPDX predicate", &predicate); err != nil {
		return err
	}
	if predicate.SPDXVersion != "SPDX-2.2" && predicate.SPDXVersion != "SPDX-2.3" {
		return fmt.Errorf("spdxVersion = %q, want SPDX-2.2 or SPDX-2.3", predicate.SPDXVersion)
	}
	if predicate.SPDXID != "SPDXRef-DOCUMENT" {
		return fmt.Errorf("SPDXID = %q, want SPDXRef-DOCUMENT", predicate.SPDXID)
	}
	if strings.TrimSpace(predicate.Name) == "" {
		return fmt.Errorf("name is required")
	}
	if predicate.DataLicense != "CC0-1.0" {
		return fmt.Errorf("dataLicense = %q, want CC0-1.0", predicate.DataLicense)
	}
	if strings.TrimSpace(predicate.DocumentNamespace) == "" {
		return fmt.Errorf("documentNamespace is required")
	}
	if err := validateAbsoluteURI(predicate.DocumentNamespace, "documentNamespace"); err != nil {
		return err
	}
	if _, err := time.Parse(time.RFC3339Nano, predicate.CreationInfo.Created); err != nil {
		return fmt.Errorf("creationInfo.created must be RFC3339: %w", err)
	}
	if len(predicate.CreationInfo.Creators) == 0 {
		return fmt.Errorf("creationInfo.creators is required")
	}
	for _, creator := range predicate.CreationInfo.Creators {
		if strings.TrimSpace(creator) == "" {
			return fmt.Errorf("creationInfo.creators contains an empty creator")
		}
	}
	if len(predicate.Packages) == 0 {
		return fmt.Errorf("packages is required")
	}
	packageIDs := make(map[string]struct{}, len(predicate.Packages))
	productPackage := false
	for _, pkg := range predicate.Packages {
		if !strings.HasPrefix(pkg.SPDXID, "SPDXRef-") || pkg.SPDXID == "SPDXRef-" {
			return fmt.Errorf("package has invalid SPDXID %q", pkg.SPDXID)
		}
		if strings.TrimSpace(pkg.Name) == "" {
			return fmt.Errorf("package %s has no name", pkg.SPDXID)
		}
		if _, exists := packageIDs[pkg.SPDXID]; exists {
			return fmt.Errorf("duplicate package SPDXID %q", pkg.SPDXID)
		}
		packageIDs[pkg.SPDXID] = struct{}{}
		if pkg.Name == "pgdrill" || pkg.Name == "github.com/r314tive/pgdrill" {
			productPackage = true
		}
	}
	if !productPackage {
		return fmt.Errorf("packages do not contain the pgdrill package")
	}
	if len(predicate.Relationships) == 0 {
		return fmt.Errorf("relationships is required")
	}
	describesPackage := false
	for _, relationship := range predicate.Relationships {
		if strings.TrimSpace(relationship.SPDXElementID) == "" ||
			strings.TrimSpace(relationship.RelatedSPDXElement) == "" ||
			strings.TrimSpace(relationship.RelationshipType) == "" {
			return fmt.Errorf("relationship has an empty endpoint or type")
		}
		_, targetPackage := packageIDs[relationship.RelatedSPDXElement]
		describesPackage = describesPackage ||
			relationship.SPDXElementID == "SPDXRef-DOCUMENT" &&
				relationship.RelationshipType == "DESCRIBES" &&
				targetPackage
	}
	if !describesPackage {
		return fmt.Errorf("relationships do not contain a document DESCRIBES package relation")
	}
	return nil
}

func validateSLSAProvenancePredicate(predicateType string, data json.RawMessage) error {
	if err := requireNonEmptyJSONObject(data, "SLSA provenance predicate"); err != nil {
		return err
	}
	switch predicateType {
	case provenancePredicateV1:
		var predicate slsaProvenanceV1
		if err := decodeOCIJSON(data, "SLSA v1 provenance predicate", &predicate); err != nil {
			return err
		}
		if strings.TrimSpace(predicate.BuildDefinition.BuildType) == "" {
			return fmt.Errorf("buildDefinition.buildType is required")
		}
		if err := validateAbsoluteURI(
			predicate.BuildDefinition.BuildType,
			"buildDefinition.buildType",
		); err != nil {
			return err
		}
		if err := requireJSONObject(
			predicate.BuildDefinition.ExternalParameters,
			"buildDefinition.externalParameters",
		); err != nil {
			return err
		}
		if predicate.RunDetails.Builder.ID == nil ||
			strings.TrimSpace(*predicate.RunDetails.Builder.ID) == "" {
			return fmt.Errorf("runDetails.builder.id is required")
		}
		if err := validateAbsoluteURI(*predicate.RunDetails.Builder.ID, "runDetails.builder.id"); err != nil {
			return err
		}
		return validateProvenanceMaterials(predicate.BuildDefinition.ResolvedDependencies)
	case provenancePredicateV02:
		var predicate slsaProvenanceV02
		if err := decodeOCIJSON(data, "SLSA v0.2 provenance predicate", &predicate); err != nil {
			return err
		}
		if predicate.Builder.ID == nil || strings.TrimSpace(*predicate.Builder.ID) == "" {
			return fmt.Errorf("builder.id is required")
		}
		if err := validateAbsoluteURI(*predicate.Builder.ID, "builder.id"); err != nil {
			return err
		}
		if strings.TrimSpace(predicate.BuildType) == "" {
			return fmt.Errorf("buildType is required")
		}
		if err := validateAbsoluteURI(predicate.BuildType, "buildType"); err != nil {
			return err
		}
		return validateProvenanceMaterials(predicate.Materials)
	default:
		return fmt.Errorf("predicate type %q is unsupported", predicateType)
	}
}

func validateProvenanceMaterials(materials []provenanceMaterial) error {
	if len(materials) == 0 {
		return fmt.Errorf("resolved build materials are required")
	}
	for _, material := range materials {
		if strings.TrimSpace(material.URI) == "" {
			return fmt.Errorf("build material URI is required")
		}
		if err := validateAbsoluteURI(material.URI, "build material URI"); err != nil {
			return err
		}
		if len(material.Digest) == 0 {
			return fmt.Errorf("build material %q has no digest", material.URI)
		}
		supportedDigest := false
		for algorithm, digest := range material.Digest {
			if strings.TrimSpace(algorithm) == "" || strings.TrimSpace(digest) == "" {
				return fmt.Errorf("build material %q has an empty digest", material.URI)
			}
			switch algorithm {
			case "sha1":
				if !canonicalHexDigest(digest, 40) {
					return fmt.Errorf("build material %q has invalid sha1 digest", material.URI)
				}
				supportedDigest = true
			case "sha256":
				if !canonicalHexDigest(digest, 64) {
					return fmt.Errorf("build material %q has invalid sha256 digest", material.URI)
				}
				supportedDigest = true
			case "sha512":
				if !canonicalHexDigest(digest, 128) {
					return fmt.Errorf("build material %q has invalid sha512 digest", material.URI)
				}
				supportedDigest = true
			case "gitCommit":
				if !canonicalHexDigest(digest, 40) && !canonicalHexDigest(digest, 64) {
					return fmt.Errorf("build material %q has invalid gitCommit digest", material.URI)
				}
				supportedDigest = true
			}
		}
		if !supportedDigest {
			return fmt.Errorf("build material %q has no supported digest", material.URI)
		}
	}
	return nil
}

func validateSLSAProvenanceIdentity(
	predicateType string,
	data json.RawMessage,
	opts OCIOptions,
	expectedDate time.Time,
) error {
	var parameters json.RawMessage
	var materials []provenanceMaterial
	switch predicateType {
	case provenancePredicateV1:
		var predicate slsaProvenanceV1
		if err := decodeOCIJSON(data, "SLSA v1 provenance predicate", &predicate); err != nil {
			return err
		}
		parameters = predicate.BuildDefinition.ExternalParameters
		materials = predicate.BuildDefinition.ResolvedDependencies
	case provenancePredicateV02:
		var predicate slsaProvenanceV02
		if err := decodeOCIJSON(data, "SLSA v0.2 provenance predicate", &predicate); err != nil {
			return err
		}
		parameters = predicate.Invocation
		materials = predicate.Materials
	default:
		return fmt.Errorf("predicate type %q is unsupported", predicateType)
	}

	args, err := provenanceBuildArgs(parameters)
	if err != nil {
		return err
	}
	expectedArgs := map[string]string{
		"build-arg:ARCHIVE_VERSION":   strings.TrimPrefix(opts.Version, "v"),
		"build-arg:COMMIT":            opts.Commit,
		"build-arg:CREATED":           expectedDate.Format(time.RFC3339),
		"build-arg:SOURCE_DATE_EPOCH": strconv.FormatInt(expectedDate.Unix(), 10),
		"build-arg:VERSION":           opts.Version,
	}
	for name, want := range expectedArgs {
		if got := args[name]; got != want {
			return fmt.Errorf("provenance argument %s = %q, want %q", name, got, want)
		}
	}

	wantBaseDigest := strings.TrimPrefix(containerBaseDigest, "sha256:")
	for _, material := range materials {
		if material.Digest["sha256"] == wantBaseDigest {
			return nil
		}
	}
	return fmt.Errorf("provenance materials do not contain base image digest %s", containerBaseDigest)
}

func provenanceBuildArgs(data json.RawMessage) (map[string]string, error) {
	var parameters map[string]json.RawMessage
	if err := decodeOCIJSON(data, "SLSA provenance build parameters", &parameters); err != nil {
		return nil, err
	}
	// Match schema keys exactly; struct decoding also accepts case-folded keys.
	candidates := []json.RawMessage{parameters["args"]}
	for _, name := range []string{"parameters", "request"} {
		if value, ok := parameters[name]; ok {
			var nested map[string]json.RawMessage
			if err := decodeOCIJSON(value, "SLSA provenance "+name, &nested); err != nil {
				return nil, err
			}
			candidates = append(candidates, nested["args"])
		}
	}
	var selected json.RawMessage
	for _, args := range candidates {
		if len(args) == 0 {
			continue
		}
		if len(selected) != 0 {
			return nil, fmt.Errorf("SLSA provenance has ambiguous build argument locations")
		}
		selected = args
	}
	if len(selected) != 0 {
		var args map[string]string
		if err := decodeOCIJSON(selected, "SLSA provenance build arguments", &args); err != nil {
			return nil, err
		}
		if len(args) != 0 {
			return args, nil
		}
	}
	return nil, fmt.Errorf("SLSA provenance has no build arguments")
}

func canonicalHexDigest(value string, length int) bool {
	return len(value) == length && value == strings.ToLower(value) && isHex(value)
}

func validateAbsoluteURI(value, name string) error {
	if value != strings.TrimSpace(value) {
		return fmt.Errorf("%s must be an absolute URI", name)
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" {
		return fmt.Errorf("%s must be an absolute URI", name)
	}
	return nil
}

func requireJSONObject(data json.RawMessage, name string) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return fmt.Errorf("%s is missing or null", name)
	}
	if trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return fmt.Errorf("%s must be a JSON object", name)
	}
	return nil
}

func requireNonEmptyJSONObject(data json.RawMessage, name string) error {
	if err := requireJSONObject(data, name); err != nil {
		return err
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("{}")) {
		return fmt.Errorf("%s must not be empty", name)
	}
	return nil
}

func descriptorBlob(files map[string][]byte, descriptor ociDescriptor) ([]byte, error) {
	if !canonicalSHA256(descriptor.Digest) {
		return nil, fmt.Errorf("OCI descriptor has invalid digest %q", descriptor.Digest)
	}
	name := "blobs/sha256/" + strings.TrimPrefix(descriptor.Digest, "sha256:")
	data, ok := files[name]
	if !ok {
		return nil, fmt.Errorf("OCI descriptor blob %s is missing", descriptor.Digest)
	}
	if int64(len(data)) != descriptor.Size {
		return nil, fmt.Errorf(
			"OCI descriptor %s size = %d, want %d",
			descriptor.Digest,
			len(data),
			descriptor.Size,
		)
	}
	return data, nil
}

func readReleaseBinary(
	distDir,
	version,
	commit string,
	releaseTime time.Time,
	architecture string,
) ([]byte, error) {
	versionName := strings.TrimPrefix(version, "v")
	root := fmt.Sprintf("pgdrill_%s_linux_%s", versionName, architecture)
	archivePath := filepath.Join(distDir, root+".tar.gz")
	binary, err := readReleaseBinaryArchive(
		archivePath,
		root+"/pgdrill",
		releaseArchiveLimits{
			compressedBytes: maxReleaseArchiveBytes,
			expandedBytes:   maxReleaseExpandedBytes,
			aggregateBytes:  maxReleaseExpandedBytes,
			entries:         maxReleaseArchiveEntries,
			entryBytes:      maxOCIFileBytes,
		},
	)
	if err != nil {
		return nil, err
	}
	if err := validateReleaseBinaryIdentity(
		binary,
		version,
		commit,
		releaseTime,
		architecture,
	); err != nil {
		return nil, err
	}
	return binary, nil
}

func validateReleaseBinaryIdentity(
	binary []byte,
	version,
	commit string,
	releaseTime time.Time,
	architecture string,
) error {
	expected := []struct {
		name  string
		value string
	}{
		{name: "version", value: version},
		{name: "commit", value: commit},
		{name: "build date", value: releaseTime.UTC().Format(time.RFC3339)},
	}
	for _, field := range expected {
		if !bytes.Contains(binary, []byte(field.value)) {
			return fmt.Errorf(
				"release archive linux/%s pgdrill does not contain expected %s %q",
				architecture,
				field.name,
				field.value,
			)
		}
	}
	return nil
}

func readReleaseBinaryArchive(
	archivePath,
	expected string,
	limits releaseArchiveLimits,
) ([]byte, error) {
	file, err := os.Open(archivePath)
	if err != nil {
		return nil, fmt.Errorf("open release archive %s: %w", archivePath, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat release archive %s: %w", archivePath, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("release archive %s is not a regular file", archivePath)
	}
	if info.Size() < 0 || info.Size() > limits.compressedBytes {
		return nil, fmt.Errorf(
			"release archive %s exceeds %d compressed bytes",
			archivePath,
			limits.compressedBytes,
		)
	}
	gzipReader, err := gzip.NewReader(io.LimitReader(file, limits.compressedBytes+1))
	if err != nil {
		return nil, fmt.Errorf("open release archive gzip %s: %w", archivePath, err)
	}
	defer gzipReader.Close()
	expanded := &countingReader{
		reader: io.LimitReader(gzipReader, limits.expandedBytes+1),
	}
	reader := tar.NewReader(expanded)
	var binary []byte
	var total int64
	entries := 0
	for {
		header, err := reader.Next()
		if expanded.bytes > limits.expandedBytes {
			return nil, fmt.Errorf(
				"release archive %s exceeds %d expanded bytes",
				archivePath,
				limits.expandedBytes,
			)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read release archive %s: %w", archivePath, err)
		}
		entries++
		if entries > limits.entries {
			return nil, fmt.Errorf(
				"release archive %s exceeds %d entries",
				archivePath,
				limits.entries,
			)
		}
		if header.Size < 0 || header.Size > limits.entryBytes {
			return nil, fmt.Errorf(
				"release archive entry %q has invalid size %d; limit is %d bytes",
				header.Name,
				header.Size,
				limits.entryBytes,
			)
		}
		total += header.Size
		if total > limits.aggregateBytes {
			return nil, fmt.Errorf(
				"release archive %s exceeds %d aggregate entry bytes",
				archivePath,
				limits.aggregateBytes,
			)
		}
		if header.Typeflag == tar.TypeDir {
			continue
		}
		if !isRegularTarType(header.Typeflag) {
			return nil, fmt.Errorf(
				"release archive entry %q is not a regular file",
				header.Name,
			)
		}
		if header.Name != expected {
			continue
		}
		if binary != nil {
			return nil, fmt.Errorf("release archive %s has duplicate pgdrill", archivePath)
		}
		if header.FileInfo().Mode().Perm() != 0o755 {
			return nil, fmt.Errorf("release archive pgdrill mode is not 0755")
		}
		binary, err = io.ReadAll(io.LimitReader(reader, limits.entryBytes+1))
		if err != nil {
			return nil, fmt.Errorf("read release archive pgdrill: %w", err)
		}
		if int64(len(binary)) != header.Size {
			return nil, fmt.Errorf(
				"release archive pgdrill size = %d, want %d",
				len(binary),
				header.Size,
			)
		}
		if expanded.bytes > limits.expandedBytes {
			return nil, fmt.Errorf(
				"release archive %s exceeds %d expanded bytes",
				archivePath,
				limits.expandedBytes,
			)
		}
	}
	if binary == nil {
		return nil, fmt.Errorf("release archive %s has no pgdrill binary", archivePath)
	}
	return binary, nil
}

func readBinaryFromLayer(data []byte, mediaType string) (ociLayerBinaryState, error) {
	var source io.Reader = bytes.NewReader(data)
	var gzipReader *gzip.Reader
	switch mediaType {
	case "application/vnd.oci.image.layer.v1.tar+gzip":
		reader, err := gzip.NewReader(source)
		if err != nil {
			return ociLayerBinaryState{}, err
		}
		gzipReader = reader
		source = reader
	case "application/vnd.oci.image.layer.v1.tar":
	default:
		return ociLayerBinaryState{}, fmt.Errorf("unsupported OCI layer media type %q", mediaType)
	}
	if gzipReader != nil {
		defer gzipReader.Close()
	}
	bounded := &countingReader{
		reader: io.LimitReader(source, maxOCILayerBytes+1),
	}
	reader := tar.NewReader(bounded)
	state := ociLayerBinaryState{}
	seen := make(map[string]struct{})
	ancestorReplacement := false
	for entries := 0; ; entries++ {
		if entries >= maxOCILayerEntries {
			return ociLayerBinaryState{}, fmt.Errorf(
				"OCI layer exceeds %d entries",
				maxOCILayerEntries,
			)
		}
		header, err := reader.Next()
		if bounded.bytes > maxOCILayerBytes {
			return ociLayerBinaryState{}, fmt.Errorf(
				"OCI layer exceeds %d uncompressed bytes",
				maxOCILayerBytes,
			)
		}
		if errors.Is(err, io.EOF) {
			if state.Found && ancestorReplacement {
				return ociLayerBinaryState{}, fmt.Errorf(
					"OCI layer replaces a pgdrill parent directory with a non-directory entry",
				)
			}
			return state, nil
		}
		if err != nil {
			return ociLayerBinaryState{}, err
		}
		name, err := normalizeOCILayerPath(header.Name)
		if err != nil {
			return ociLayerBinaryState{}, err
		}
		if name == "." {
			if header.Typeflag != tar.TypeDir {
				return ociLayerBinaryState{}, fmt.Errorf(
					"OCI layer root entry is not a directory",
				)
			}
			continue
		}
		if _, duplicate := seen[name]; duplicate {
			return ociLayerBinaryState{}, fmt.Errorf(
				"OCI layer contains duplicate entry %q",
				name,
			)
		}
		seen[name] = struct{}{}

		if removesContainerBinary(name) {
			state.Removed = true
		}
		if isContainerBinaryAncestor(name) &&
			header.Typeflag != tar.TypeDir {
			state.Removed = true
			ancestorReplacement = true
		}
		if name != containerBinaryPath {
			continue
		}
		if state.Found {
			return ociLayerBinaryState{}, fmt.Errorf("OCI layer contains duplicate pgdrill entry")
		}
		if !isRegularTarType(header.Typeflag) {
			return ociLayerBinaryState{}, fmt.Errorf("pgdrill layer entry is not a regular file")
		}
		binary, err := io.ReadAll(io.LimitReader(reader, maxOCIFileBytes+1))
		if err != nil {
			return ociLayerBinaryState{}, err
		}
		if len(binary) > maxOCIFileBytes {
			return ociLayerBinaryState{}, fmt.Errorf(
				"pgdrill layer entry exceeds %d bytes",
				maxOCIFileBytes,
			)
		}
		state.Binary = binary
		state.Mode = header.FileInfo().Mode()
		state.Found = true
	}
}

func normalizeOCILayerPath(value string) (string, error) {
	for strings.HasPrefix(value, "./") {
		value = strings.TrimPrefix(value, "./")
	}
	name := path.Clean(value)
	if strings.HasPrefix(name, "/") ||
		name == ".." ||
		strings.HasPrefix(name, "../") {
		return "", fmt.Errorf("OCI layer has unsafe path %q", value)
	}
	return name, nil
}

func removesContainerBinary(name string) bool {
	switch name {
	case ".wh.usr",
		".wh..wh..opq",
		"usr/.wh.local",
		"usr/.wh..wh..opq",
		"usr/local/.wh.bin",
		"usr/local/.wh..wh..opq",
		"usr/local/bin/.wh.pgdrill",
		"usr/local/bin/.wh..wh..opq":
		return true
	default:
		return false
	}
}

func isContainerBinaryAncestor(name string) bool {
	switch name {
	case "usr", "usr/local", "usr/local/bin":
		return true
	default:
		return false
	}
}

type countingReader struct {
	reader io.Reader
	bytes  int64
}

func (r *countingReader) Read(buffer []byte) (int, error) {
	read, err := r.reader.Read(buffer)
	r.bytes += int64(read)
	return read, err
}

func decodeOCIJSON(data []byte, name string, target any) error {
	if len(data) == 0 {
		return fmt.Errorf("%s is missing or empty", name)
	}
	if err := jsonutil.DecodeOne(data, target); err != nil {
		return fmt.Errorf("decode %s: %w", name, err)
	}
	return nil
}

func canonicalSHA256(value string) bool {
	if !strings.HasPrefix(value, "sha256:") || len(value) != len("sha256:")+64 {
		return false
	}
	digest := strings.TrimPrefix(value, "sha256:")
	return isHex(digest) && digest == strings.ToLower(digest)
}

func isRegularTarType(typeFlag byte) bool {
	//lint:ignore SA1019 TypeRegA remains valid input for legacy tar archives
	return typeFlag == tar.TypeReg || typeFlag == tar.TypeRegA
}

func platformName(platform *ociPlatform) string {
	if platform == nil {
		return "<none>"
	}
	name := platform.OS + "/" + platform.Architecture
	if platform.Variant != "" {
		name += "/" + platform.Variant
	}
	return name
}

func countExactString(values []string, target string) int {
	count := 0
	for _, value := range values {
		if value == target {
			count++
		}
	}
	return count
}
