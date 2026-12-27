package release

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

const (
	ociTestVersion = "v0.3.0-alpha.5"
	ociTestCommit  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	ociTestDate    = "2026-07-28T00:00:00Z"
)

type ociFixtureOptions struct {
	corruptBlob     bool
	directRoot      bool
	duplicateSBOM   bool
	emptyPredicates bool
	missingArm64    bool
	missingSBOM     bool
	mixedRoot       bool
	statementType   string
	staleIdentity   bool
	staleProvenance bool
	wrongBinary     bool
	wrongImageUser  bool
	staleLicense    string
	whiteoutBinary  bool
}

func TestPlatformName(t *testing.T) {
	tests := []struct {
		name     string
		platform *ociPlatform
		want     string
	}{
		{name: "missing", want: "<none>"},
		{name: "base", platform: &ociPlatform{OS: "linux", Architecture: "amd64"}, want: "linux/amd64"},
		{name: "variant", platform: &ociPlatform{OS: "linux", Architecture: "arm64", Variant: "v8"}, want: "linux/arm64/v8"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := platformName(test.platform); got != test.want {
				t.Fatalf("platformName() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestVerifyOCIArchive(t *testing.T) {
	archive, dist := writeOCIFixture(t, ociFixtureOptions{})
	result, err := VerifyOCIArchive(OCIOptions{
		ArchivePath: archive,
		DistDir:     dist,
		Version:     ociTestVersion,
		Commit:      ociTestCommit,
		Date:        ociTestDate,
	})
	if err != nil {
		t.Fatalf("VerifyOCIArchive() error = %v", err)
	}
	wantPlatforms := []string{"linux/amd64", "linux/arm64"}
	if !slices.Equal(result.Platforms, wantPlatforms) {
		t.Fatalf("platforms = %#v, want %#v", result.Platforms, wantPlatforms)
	}
	if !canonicalSHA256(result.IndexDigest) {
		t.Fatalf("index digest = %q", result.IndexDigest)
	}
	for _, platform := range wantPlatforms {
		if !canonicalSHA256(result.ManifestDigests[platform]) {
			t.Fatalf(
				"manifest digest for %s = %q",
				platform,
				result.ManifestDigests[platform],
			)
		}
	}
}

func TestVerifyOCIArchiveRejectsStaleReleaseBinaryIdentity(t *testing.T) {
	archive, dist := writeOCIFixture(t, ociFixtureOptions{staleIdentity: true})
	_, err := VerifyOCIArchive(OCIOptions{
		ArchivePath: archive,
		DistDir:     dist,
		Version:     ociTestVersion,
		Commit:      ociTestCommit,
		Date:        ociTestDate,
	})
	if err == nil || !strings.Contains(err.Error(), "does not contain expected commit") {
		t.Fatalf("VerifyOCIArchive(stale release identity) error = %v", err)
	}
}

func TestValidateReleaseBinaryIdentityRequiresEveryExactField(t *testing.T) {
	releaseTime, err := time.Parse(time.RFC3339, ociTestDate)
	if err != nil {
		t.Fatal(err)
	}
	binary := []byte(strings.Join([]string{
		ociTestVersion,
		ociTestCommit,
		releaseTime.UTC().Format(time.RFC3339),
	}, "\x00"))
	if err := validateReleaseBinaryIdentity(
		binary,
		ociTestVersion,
		ociTestCommit,
		releaseTime,
		"amd64",
	); err != nil {
		t.Fatalf("validateReleaseBinaryIdentity(valid) error = %v", err)
	}

	tests := []struct {
		name        string
		version     string
		commit      string
		releaseTime time.Time
		want        string
	}{
		{
			name:        "version",
			version:     "v0.3.0-alpha.6",
			commit:      ociTestCommit,
			releaseTime: releaseTime,
			want:        "expected version",
		},
		{
			name:        "commit",
			version:     ociTestVersion,
			commit:      strings.Repeat("b", len(ociTestCommit)),
			releaseTime: releaseTime,
			want:        "expected commit",
		},
		{
			name:        "build date",
			version:     ociTestVersion,
			commit:      ociTestCommit,
			releaseTime: releaseTime.Add(time.Second),
			want:        "expected build date",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateReleaseBinaryIdentity(
				binary,
				test.version,
				test.commit,
				test.releaseTime,
				"amd64",
			)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("validateReleaseBinaryIdentity() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestVerifyOCIArchiveReturnsVerifiedIndexIdentity(t *testing.T) {
	t.Run("nested root returns referenced index digest", func(t *testing.T) {
		archive, dist := writeOCIFixture(t, ociFixtureOptions{})
		files, err := readOCIArchive(archive)
		if err != nil {
			t.Fatal(err)
		}
		var root ociIndex
		if err := decodeOCIJSON(files["index.json"], "test root", &root); err != nil {
			t.Fatal(err)
		}
		result, err := VerifyOCIArchive(OCIOptions{
			ArchivePath: archive,
			DistDir:     dist,
			Version:     ociTestVersion,
			Commit:      ociTestCommit,
			Date:        ociTestDate,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got, want := result.IndexDigest, root.Manifests[0].Digest; got != want {
			t.Fatalf("IndexDigest = %q, want referenced index %q", got, want)
		}
	})

	t.Run("direct root hashes exact bytes", func(t *testing.T) {
		archive, dist := writeOCIFixture(t, ociFixtureOptions{directRoot: true})
		files, err := readOCIArchive(archive)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(files["index.json"])
		want := "sha256:" + hex.EncodeToString(sum[:])
		result, err := VerifyOCIArchive(OCIOptions{
			ArchivePath: archive,
			DistDir:     dist,
			Version:     ociTestVersion,
			Commit:      ociTestCommit,
			Date:        ociTestDate,
		})
		if err != nil {
			t.Fatal(err)
		}
		if result.IndexDigest != want {
			t.Fatalf("IndexDigest = %q, want raw root digest %q", result.IndexDigest, want)
		}
	})

	t.Run("mixed root is ambiguous", func(t *testing.T) {
		archive, dist := writeOCIFixture(t, ociFixtureOptions{mixedRoot: true})
		_, err := VerifyOCIArchive(OCIOptions{
			ArchivePath: archive,
			DistDir:     dist,
			Version:     ociTestVersion,
			Commit:      ociTestCommit,
			Date:        ociTestDate,
		})
		if err == nil || !strings.Contains(err.Error(), "mixes nested indexes and manifests") {
			t.Fatalf("VerifyOCIArchive() error = %v", err)
		}
	})
}

func TestVerifyOCIArchiveAcceptsInTotoStatementVersions(t *testing.T) {
	for _, statementType := range []string{
		inTotoStatementTypeV01,
		inTotoStatementTypeV1,
	} {
		t.Run(statementType, func(t *testing.T) {
			archive, dist := writeOCIFixture(t, ociFixtureOptions{
				statementType: statementType,
			})
			_, err := VerifyOCIArchive(OCIOptions{
				ArchivePath: archive,
				DistDir:     dist,
				Version:     ociTestVersion,
				Commit:      ociTestCommit,
				Date:        ociTestDate,
			})
			if err != nil {
				t.Fatalf("VerifyOCIArchive() error = %v", err)
			}
		})
	}
}

func TestVerifyOCIArchiveRejectsBrokenContracts(t *testing.T) {
	tests := []struct {
		name    string
		options ociFixtureOptions
		want    string
	}{
		{
			name:    "corrupt content addressed blob",
			options: ociFixtureOptions{corruptBlob: true},
			want:    "content digest",
		},
		{
			name:    "missing platform",
			options: ociFixtureOptions{missingArm64: true},
			want:    "platform count",
		},
		{
			name:    "missing sbom",
			options: ociFixtureOptions{missingSBOM: true},
			want:    "no SPDX SBOM",
		},
		{
			name:    "empty predicates",
			options: ociFixtureOptions{emptyPredicates: true},
			want:    "must not be empty",
		},
		{
			name:    "duplicate sbom",
			options: ociFixtureOptions{duplicateSBOM: true},
			want:    "duplicate SPDX SBOM",
		},
		{
			name: "unsupported in-toto statement",
			options: ociFixtureOptions{
				statementType: "https://in-toto.io/Statement/v2",
			},
			want: "in-toto statement type",
		},
		{
			name:    "stale provenance identity",
			options: ociFixtureOptions{staleProvenance: true},
			want:    "build-arg:COMMIT",
		},
		{
			name:    "binary differs from archive",
			options: ociFixtureOptions{wrongBinary: true},
			want:    "does not match",
		},
		{
			name:    "root runtime user",
			options: ociFixtureOptions{wrongImageUser: true},
			want:    "image user",
		},
		{
			name:    "internal use license on one platform",
			options: ociFixtureOptions{staleLicense: "LicenseRef-pgdrill-Internal-Use-1.0"},
			want:    "image label org.opencontainers.image.licenses",
		},
		{
			name:    "PolyForm license on one platform",
			options: ociFixtureOptions{staleLicense: "PolyForm-Noncommercial-1.0.0"},
			want:    "image label org.opencontainers.image.licenses",
		},
		{
			name:    "later layer removes binary",
			options: ociFixtureOptions{whiteoutBinary: true},
			want:    "has no /usr/local/bin/pgdrill",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			archive, dist := writeOCIFixture(t, test.options)
			_, err := VerifyOCIArchive(OCIOptions{
				ArchivePath: archive,
				DistDir:     dist,
				Version:     ociTestVersion,
				Commit:      ociTestCommit,
				Date:        ociTestDate,
			})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("VerifyOCIArchive() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateAttestationPredicatesRejectsMissingStructure(t *testing.T) {
	tests := []struct {
		name          string
		predicateType string
		predicate     any
		want          string
	}{
		{name: "missing SPDX predicate", predicateType: spdxPredicateType, want: "missing or null"},
		{name: "null SPDX predicate", predicateType: spdxPredicateType, predicate: nil, want: "missing or null"},
		{name: "empty SPDX predicate", predicateType: spdxPredicateType, predicate: map[string]any{}, want: "must not be empty"},
		{name: "wrong SPDX shape", predicateType: spdxPredicateType, predicate: []any{}, want: "JSON object"},
		{
			name:          "unsupported SPDX version",
			predicateType: spdxPredicateType,
			predicate: func() any {
				value := validSPDXPredicate()
				value["spdxVersion"] = "SPDX-3.0"
				return value
			}(),
			want: "spdxVersion",
		},
		{
			name:          "SPDX without document package relation",
			predicateType: spdxPredicateType,
			predicate: func() any {
				value := validSPDXPredicate()
				value["relationships"] = []any{map[string]any{
					"spdxElementId":      "SPDXRef-Package-pgdrill",
					"relationshipType":   "CONTAINS",
					"relatedSpdxElement": "SPDXRef-File-pgdrill",
				}}
				return value
			}(),
			want: "DESCRIBES package",
		},
		{
			name:          "SPDX without pgdrill package",
			predicateType: spdxPredicateType,
			predicate: func() any {
				value := validSPDXPredicate()
				value["packages"].([]any)[0].(map[string]any)["name"] = "unrelated"
				return value
			}(),
			want: "pgdrill package",
		},
		{
			name:          "SLSA v1 without builder identity",
			predicateType: provenancePredicateV1,
			predicate: func() any {
				value := validSLSAProvenancePredicate()
				value["runDetails"].(map[string]any)["builder"] = map[string]any{"id": ""}
				return value
			}(),
			want: "builder.id is required",
		},
		{
			name:          "SLSA v1 with malformed builder identity",
			predicateType: provenancePredicateV1,
			predicate: func() any {
				value := validSLSAProvenancePredicate()
				value["runDetails"].(map[string]any)["builder"] = map[string]any{"id": "not a URI"}
				return value
			}(),
			want: "absolute URI",
		},
		{
			name:          "SLSA v1 without materials",
			predicateType: provenancePredicateV1,
			predicate: func() any {
				value := validSLSAProvenancePredicate()
				value["buildDefinition"].(map[string]any)["resolvedDependencies"] = []any{}
				return value
			}(),
			want: "materials are required",
		},
		{
			name:          "SLSA v1 with malformed material digest",
			predicateType: provenancePredicateV1,
			predicate: func() any {
				value := validSLSAProvenancePredicate()
				dependencies := value["buildDefinition"].(map[string]any)["resolvedDependencies"].([]any)
				dependencies[0].(map[string]any)["digest"] = map[string]string{"sha256": "x"}
				return value
			}(),
			want: "invalid sha256 digest",
		},
		{
			name:          "unsupported SLSA version",
			predicateType: "https://slsa.dev/provenance/v2",
			predicate:     validSLSAProvenancePredicate(),
			want:          "unsupported",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var data []byte
			if test.predicate != nil {
				data = marshalJSON(t, test.predicate)
			} else if strings.HasPrefix(test.name, "null") {
				data = []byte("null")
			}
			var err error
			switch test.predicateType {
			case spdxPredicateType:
				err = validateSPDXPredicate(data)
			default:
				err = validateSLSAProvenancePredicate(test.predicateType, data)
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("validation error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestLegacyBuildKitProvenanceRequiresBuilderIdentity(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "buildkit-provenance-v0.2.json"))
	if err != nil {
		t.Fatal(err)
	}
	var statement inTotoStatement
	if err := decodeOCIJSON(data, "legacy BuildKit provenance fixture", &statement); err != nil {
		t.Fatal(err)
	}
	if err := validateSLSAProvenancePredicate(
		statement.PredicateType,
		statement.Predicate,
	); err == nil || !strings.Contains(err.Error(), "builder.id is required") {
		t.Fatalf("legacy empty builder identity error = %v", err)
	}

	var predicate map[string]any
	if err := json.Unmarshal(statement.Predicate, &predicate); err != nil {
		t.Fatal(err)
	}
	predicate["builder"].(map[string]any)["id"] = "urn:pgdrill:builder:local-buildkit"
	if err := validateSLSAProvenancePredicate(
		statement.PredicateType,
		marshalJSON(t, predicate),
	); err != nil {
		t.Fatalf("legacy BuildKit shape with explicit builder identity rejected: %v", err)
	}
}

func TestValidateSLSAV1AllowsOptionalFieldsToBeAbsent(t *testing.T) {
	predicate := validSLSAProvenancePredicate()
	buildDefinition := predicate["buildDefinition"].(map[string]any)
	delete(buildDefinition, "internalParameters")
	runDetails := predicate["runDetails"].(map[string]any)
	delete(runDetails, "metadata")
	if err := validateSLSAProvenancePredicate(
		provenancePredicateV1,
		marshalJSON(t, predicate),
	); err != nil {
		t.Fatalf("optional SLSA v1 fields rejected: %v", err)
	}
}

func TestProvenanceBuildArgs(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, body, wantError string
	}{
		{"flat", `{"args":{"build-arg:COMMIT":"source"}}`, ""},
		{"v02 parameters", `{"parameters":{"args":{"build-arg:COMMIT":"source"}}}`, ""},
		{"v1 request", `{"request":{"args":{"build-arg:COMMIT":"source"}}}`, ""},
		{"missing", `{}`, "no build arguments"},
		{"root request only", `{"request":{"root":{"request":{"args":{"build-arg:COMMIT":"source"}}}}}`, "no build arguments"},
		{"case folded request", `{"Request":{"args":{"build-arg:COMMIT":"source"}}}`, "no build arguments"},
		{"case folded args", `{"request":{"Args":{"build-arg:COMMIT":"source"}}}`, "no build arguments"},
		{"empty request", `{"request":{"args":{}}}`, "no build arguments"},
		{"null request", `{"request":null}`, "no build arguments"},
		{"null args", `{"request":{"args":null}}`, "no build arguments"},
		{"numeric argument", `{"request":{"args":{"build-arg:COMMIT":1}}}`, "decode"},
		{"array args", `{"request":{"args":[]}}`, "decode"},
		{"duplicate argument", `{"request":{"args":{"build-arg:COMMIT":"source","build-arg:COMMIT":"other"}}}`, "decode"},
		{"conflicting locations", `{"args":{"build-arg:COMMIT":"source"},"request":{"args":{"build-arg:COMMIT":"other"}}}`, "ambiguous"},
		{"identical locations", `{"parameters":{"args":{"build-arg:COMMIT":"source"}},"request":{"args":{"build-arg:COMMIT":"source"}}}`, "ambiguous"},
		{"empty alternative", `{"args":{},"request":{"args":{"build-arg:COMMIT":"source"}}}`, "ambiguous"},
		{"null alternative", `{"args":null,"request":{"args":{"build-arg:COMMIT":"source"}}}`, "ambiguous"},
	} {
		t.Run(test.name, func(t *testing.T) {
			args, err := provenanceBuildArgs(json.RawMessage(test.body))
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("args = %v, error = %v, want %q", args, err, test.wantError)
				}
				return
			}
			if err != nil || len(args) != 1 || args["build-arg:COMMIT"] != "source" {
				t.Fatalf("args = %v, error = %v", args, err)
			}
		})
	}
}

func TestSLSAV1RequestArgumentsBindReleaseIdentity(t *testing.T) {
	t.Parallel()
	date, err := time.Parse(time.RFC3339, ociTestDate)
	if err != nil {
		t.Fatal(err)
	}
	opts := OCIOptions{Version: ociTestVersion, Commit: ociTestCommit}
	for _, name := range []string{"ARCHIVE_VERSION", "VERSION", "COMMIT", "CREATED", "SOURCE_DATE_EPOCH"} {
		for _, remove := range []bool{false, true} {
			predicate := validSLSAProvenancePredicate()
			external := predicate["buildDefinition"].(map[string]any)["externalParameters"].(map[string]any)
			args := external["request"].(map[string]any)["args"].(map[string]string)
			key := "build-arg:" + name
			if remove {
				delete(args, key)
			} else {
				args[key] = "changed"
			}
			if err := validateSLSAProvenanceIdentity(provenancePredicateV1, marshalJSON(t, predicate), opts, date); err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("argument %s (removed=%v): %v", key, remove, err)
			}
		}
	}
}

func TestBuildKitV0322ProvenanceFixture(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", "buildkit-provenance-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var statement inTotoStatement
	if err := decodeOCIJSON(data, "BuildKit v0.32.2 fixture", &statement); err != nil {
		t.Fatal(err)
	}
	if err := validateSLSAProvenancePredicate(statement.PredicateType, statement.Predicate); err != nil {
		t.Fatal(err)
	}
	date, err := time.Parse(time.RFC3339, "2026-09-09T13:37:35+05:00")
	if err != nil {
		t.Fatal(err)
	}
	opts := OCIOptions{Version: "v0.3.0-alpha.31", Commit: "88c91b28a1d4ccba9a7fbcc146c044bfea2505f0"}
	if err := validateSLSAProvenanceIdentity(statement.PredicateType, statement.Predicate, opts, date); err != nil {
		t.Fatalf("captured BuildKit provenance rejected: %v", err)
	}
	opts.Commit = strings.Repeat("a", 40)
	if err := validateSLSAProvenanceIdentity(statement.PredicateType, statement.Predicate, opts, date); err == nil {
		t.Fatal("captured provenance accepted a different release commit")
	}
}

func TestReadReleaseBinaryArchiveEnforcesResourceLimits(t *testing.T) {
	writeArchive := func(t *testing.T, entries []archiveEntry) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "release.tar.gz")
		if err := writeTarGz(path, time.Unix(0, 0).UTC(), entries); err != nil {
			t.Fatal(err)
		}
		return path
	}
	defaultLimits := releaseArchiveLimits{
		compressedBytes: 1 << 20,
		expandedBytes:   1 << 20,
		aggregateBytes:  1 << 20,
		entries:         10,
		entryBytes:      1 << 10,
	}

	t.Run("compressed bytes", func(t *testing.T) {
		path := writeArchive(t, []archiveEntry{{Name: "root/pgdrill", Mode: 0o755, Body: []byte("binary")}})
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		limits := defaultLimits
		limits.compressedBytes = info.Size() - 1
		_, err = readReleaseBinaryArchive(path, "root/pgdrill", limits)
		if err == nil || !strings.Contains(err.Error(), "compressed bytes") {
			t.Fatalf("readReleaseBinaryArchive() error = %v", err)
		}
	})

	t.Run("entry count", func(t *testing.T) {
		path := writeArchive(t, []archiveEntry{
			{Name: "root/README", Mode: 0o644, Body: []byte("readme")},
			{Name: "root/pgdrill", Mode: 0o755, Body: []byte("binary")},
		})
		limits := defaultLimits
		limits.entries = 1
		_, err := readReleaseBinaryArchive(path, "root/pgdrill", limits)
		if err == nil || !strings.Contains(err.Error(), "exceeds 1 entries") {
			t.Fatalf("readReleaseBinaryArchive() error = %v", err)
		}
	})

	t.Run("expanded tar bytes", func(t *testing.T) {
		path := writeArchive(t, []archiveEntry{{
			Name: "root/pgdrill", Mode: 0o755, Body: []byte("binary"),
		}})
		limits := defaultLimits
		limits.expandedBytes = 511
		_, err := readReleaseBinaryArchive(path, "root/pgdrill", limits)
		if err == nil || !strings.Contains(err.Error(), "expanded bytes") {
			t.Fatalf("readReleaseBinaryArchive() error = %v", err)
		}
	})

	t.Run("oversized non-target entry", func(t *testing.T) {
		path := writeArchive(t, []archiveEntry{
			{Name: "root/padding", Mode: 0o644, Body: []byte("highly-compressible-padding")},
			{Name: "root/pgdrill", Mode: 0o755, Body: []byte("binary")},
		})
		limits := defaultLimits
		limits.entryBytes = 8
		_, err := readReleaseBinaryArchive(path, "root/pgdrill", limits)
		if err == nil || !strings.Contains(err.Error(), "invalid size") {
			t.Fatalf("readReleaseBinaryArchive() error = %v", err)
		}
	})

	t.Run("aggregate entry bytes", func(t *testing.T) {
		path := writeArchive(t, []archiveEntry{
			{Name: "root/padding-one", Mode: 0o644, Body: []byte("123456")},
			{Name: "root/padding-two", Mode: 0o644, Body: []byte("abcdef")},
			{Name: "root/pgdrill", Mode: 0o755, Body: []byte("binary")},
		})
		limits := defaultLimits
		limits.aggregateBytes = 10
		_, err := readReleaseBinaryArchive(path, "root/pgdrill", limits)
		if err == nil || !strings.Contains(err.Error(), "aggregate entry bytes") {
			t.Fatalf("readReleaseBinaryArchive() error = %v", err)
		}
	})

	t.Run("special entry before binary", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "release.tar.gz")
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		gzipWriter := gzip.NewWriter(file)
		tarWriter := tar.NewWriter(gzipWriter)
		if err := tarWriter.WriteHeader(&tar.Header{
			Name:     "root/link",
			Mode:     0o777,
			Typeflag: tar.TypeSymlink,
			Linkname: "pgdrill",
		}); err != nil {
			t.Fatal(err)
		}
		if err := tarWriter.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gzipWriter.Close(); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		_, err = readReleaseBinaryArchive(path, "root/pgdrill", defaultLimits)
		if err == nil || !strings.Contains(err.Error(), "is not a regular file") {
			t.Fatalf("readReleaseBinaryArchive() error = %v", err)
		}
	})
}

func TestValidateOCIOptionsAcceptsFullGitObjectIDs(t *testing.T) {
	for _, commit := range []string{strings.Repeat("a", 40), strings.Repeat("b", 64)} {
		_, _, err := validateOCIOptions(OCIOptions{
			ArchivePath: "image.tar",
			Version:     ociTestVersion,
			Commit:      commit,
			Date:        ociTestDate,
		})
		if err != nil {
			t.Fatalf("validateOCIOptions(%d-character commit) error = %v", len(commit), err)
		}
	}
	_, _, err := validateOCIOptions(OCIOptions{
		ArchivePath: "image.tar",
		Version:     ociTestVersion,
		Commit:      "abc123",
		Date:        ociTestDate,
	})
	if err == nil || !strings.Contains(err.Error(), "40- or 64-character") {
		t.Fatalf("short commit error = %v", err)
	}
}

func writeOCIFixture(t *testing.T, options ociFixtureOptions) (string, string) {
	t.Helper()
	root := t.TempDir()
	dist := filepath.Join(root, "dist")
	if err := os.MkdirAll(dist, 0o755); err != nil {
		t.Fatal(err)
	}
	releaseTime := time.Date(2026, 7, 28, 0, 0, 0, 0, time.UTC)
	architectures := []string{"amd64", "arm64"}
	if options.missingArm64 {
		architectures = architectures[:1]
	}

	blobs := map[string][]byte{}
	addBlob := func(data []byte, mediaType string) ociDescriptor {
		sum := sha256.Sum256(data)
		digest := "sha256:" + hex.EncodeToString(sum[:])
		blobs["blobs/sha256/"+strings.TrimPrefix(digest, "sha256:")] = data
		return ociDescriptor{
			MediaType: mediaType,
			Digest:    digest,
			Size:      int64(len(data)),
		}
	}

	imageDescriptors := make([]ociDescriptor, 0, len(architectures))
	for _, architecture := range architectures {
		commit := ociTestCommit
		if options.staleIdentity && architecture == "amd64" {
			commit = strings.Repeat("b", len(ociTestCommit))
		}
		releaseBinary := []byte(strings.Join([]string{
			"pgdrill-" + architecture,
			ociTestVersion,
			commit,
			ociTestDate,
		}, "\x00"))
		writeReleaseFixture(t, dist, architecture, releaseBinary, releaseTime)

		imageBinary := releaseBinary
		if options.wrongBinary && architecture == "amd64" {
			imageBinary = []byte("tampered-amd64")
		}
		layerPath := filepath.Join(root, "layer-"+architecture+".tar.gz")
		if err := writeTarGz(layerPath, releaseTime, []archiveEntry{{
			Name: containerBinaryPath,
			Mode: 0o755,
			Body: imageBinary,
		}}); err != nil {
			t.Fatal(err)
		}
		layerData, err := os.ReadFile(layerPath)
		if err != nil {
			t.Fatal(err)
		}
		layer := addBlob(layerData, "application/vnd.oci.image.layer.v1.tar+gzip")
		layers := []ociDescriptor{layer}
		if options.whiteoutBinary && architecture == "amd64" {
			whiteoutPath := filepath.Join(root, "whiteout-"+architecture+".tar.gz")
			if err := writeTarGz(
				whiteoutPath,
				releaseTime,
				[]archiveEntry{{
					Name: "usr/local/bin/.wh.pgdrill",
					Mode: 0o000,
				}},
			); err != nil {
				t.Fatal(err)
			}
			whiteoutData, err := os.ReadFile(whiteoutPath)
			if err != nil {
				t.Fatal(err)
			}
			layers = append(
				layers,
				addBlob(whiteoutData, "application/vnd.oci.image.layer.v1.tar+gzip"),
			)
		}

		user := containerUser
		if options.wrongImageUser && architecture == "amd64" {
			user = "0:0"
		}
		license := "Apache-2.0"
		if options.staleLicense != "" && architecture == "arm64" {
			license = options.staleLicense
		}
		configData := marshalJSON(t, map[string]any{
			"architecture": architecture,
			"os":           "linux",
			"config": map[string]any{
				"User":       user,
				"Env":        []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/tmp"},
				"Entrypoint": []string{"/usr/local/bin/pgdrill"},
				"WorkingDir": containerWorkingDir,
				"StopSignal": "SIGTERM",
				"Labels": map[string]string{
					"org.opencontainers.image.title":       "pgdrill",
					"org.opencontainers.image.version":     ociTestVersion,
					"org.opencontainers.image.revision":    ociTestCommit,
					"org.opencontainers.image.created":     ociTestDate,
					"org.opencontainers.image.source":      "https://github.com/r314tive/pgdrill-public",
					"org.opencontainers.image.licenses":    license,
					"org.opencontainers.image.base.name":   containerBaseName,
					"org.opencontainers.image.base.digest": containerBaseDigest,
				},
			},
		})
		config := addBlob(configData, ociConfigMediaType)
		manifestData := marshalJSON(t, ociManifest{
			SchemaVersion: 2,
			MediaType:     ociManifestMediaType,
			Config:        config,
			Layers:        layers,
		})
		manifest := addBlob(manifestData, ociManifestMediaType)
		manifest.Platform = &ociPlatform{OS: "linux", Architecture: architecture}
		imageDescriptors = append(imageDescriptors, manifest)
	}

	statementType := options.statementType
	if statementType == "" {
		statementType = inTotoStatementTypeV01
	}
	leaves := append([]ociDescriptor{}, imageDescriptors...)
	emptyConfig := addBlob([]byte("{}"), ociConfigMediaType)
	for _, image := range imageDescriptors {
		predicates := []string{provenancePredicateV1}
		if !options.missingSBOM {
			predicates = append([]string{spdxPredicateType}, predicates...)
		}
		if options.duplicateSBOM {
			predicates = append(predicates, spdxPredicateType)
		}
		layers := make([]ociDescriptor, 0, len(predicates))
		for _, predicate := range predicates {
			predicateBody := validSLSAProvenancePredicate()
			if predicate == spdxPredicateType {
				predicateBody = validSPDXPredicate()
			} else if options.staleProvenance {
				buildDefinition := predicateBody["buildDefinition"].(map[string]any)
				external := buildDefinition["externalParameters"].(map[string]any)
				args := external["request"].(map[string]any)["args"].(map[string]string)
				args["build-arg:COMMIT"] = strings.Repeat("b", len(ociTestCommit))
			}
			if options.emptyPredicates {
				predicateBody = map[string]any{}
			}
			statement := marshalJSON(t, map[string]any{
				"_type":         statementType,
				"predicateType": predicate,
				"subject": []any{map[string]any{
					"name": "pgdrill",
					"digest": map[string]string{
						"sha256": strings.TrimPrefix(image.Digest, "sha256:"),
					},
				}},
				"predicate": predicateBody,
			})
			layer := addBlob(statement, inTotoMediaType)
			layer.Annotations = map[string]string{"in-toto.io/predicate-type": predicate}
			layers = append(layers, layer)
		}
		attestationData := marshalJSON(t, ociManifest{
			SchemaVersion: 2,
			MediaType:     ociManifestMediaType,
			Config:        emptyConfig,
			Layers:        layers,
		})
		attestation := addBlob(attestationData, ociManifestMediaType)
		attestation.Platform = &ociPlatform{OS: "unknown", Architecture: "unknown"}
		attestation.Annotations = map[string]string{
			"vnd.docker.reference.type":   attestationReference,
			"vnd.docker.reference.digest": image.Digest,
		}
		leaves = append(leaves, attestation)
	}

	platformIndexData := marshalJSON(t, ociIndex{
		SchemaVersion: 2,
		MediaType:     ociIndexMediaType,
		Manifests:     leaves,
	})
	platformIndex := addBlob(platformIndexData, ociIndexMediaType)
	rootManifests := []ociDescriptor{platformIndex}
	if options.directRoot {
		rootManifests = leaves
	} else if options.mixedRoot {
		rootManifests = append(rootManifests, leaves[0])
	}
	rootIndex, err := json.MarshalIndent(ociIndex{
		SchemaVersion: 2,
		MediaType:     ociIndexMediaType,
		Manifests:     rootManifests,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	rootIndex = append(rootIndex, '\n')
	files := map[string][]byte{
		"index.json": rootIndex,
		"oci-layout": []byte(`{"imageLayoutVersion":"1.0.0"}`),
	}
	for name, data := range blobs {
		files[name] = data
	}
	if options.corruptBlob {
		for name := range files {
			if strings.HasPrefix(name, "blobs/sha256/") {
				files[name] = append(files[name], 'x')
				break
			}
		}
	}

	archive := filepath.Join(root, "image.oci.tar")
	writeOCITar(t, archive, files)
	return archive, dist
}

func validSPDXPredicate() map[string]any {
	return map[string]any{
		"SPDXID":            "SPDXRef-DOCUMENT",
		"name":              "pgdrill image",
		"spdxVersion":       "SPDX-2.3",
		"dataLicense":       "CC0-1.0",
		"documentNamespace": "https://example.invalid/spdx/pgdrill",
		"creationInfo": map[string]any{
			"created":  ociTestDate,
			"creators": []string{"Tool: syft-test"},
		},
		"packages": []any{map[string]any{
			"SPDXID": "SPDXRef-Package-pgdrill",
			"name":   "pgdrill",
		}},
		"relationships": []any{map[string]any{
			"spdxElementId":      "SPDXRef-DOCUMENT",
			"relationshipType":   "DESCRIBES",
			"relatedSpdxElement": "SPDXRef-Package-pgdrill",
		}},
	}
}

func validSLSAProvenancePredicate() map[string]any {
	return map[string]any{
		"buildDefinition": map[string]any{
			"buildType": "https://mobyproject.org/buildkit@v1",
			"externalParameters": map[string]any{
				"request": map[string]any{
					"frontend": "dockerfile.v0",
					"args": map[string]string{
						"build-arg:ARCHIVE_VERSION":   strings.TrimPrefix(ociTestVersion, "v"),
						"build-arg:COMMIT":            ociTestCommit,
						"build-arg:CREATED":           ociTestDate,
						"build-arg:SOURCE_DATE_EPOCH": "1785196800",
						"build-arg:VERSION":           ociTestVersion,
					},
				},
			},
			"internalParameters": map[string]any{"builderPlatform": "linux/amd64"},
			"resolvedDependencies": []any{map[string]any{
				"uri": "pkg:docker/debian@bookworm-slim",
				"digest": map[string]string{
					"sha256": strings.TrimPrefix(containerBaseDigest, "sha256:"),
				},
			}},
		},
		"runDetails": map[string]any{
			"builder": map[string]any{"id": "https://example.invalid/buildkit"},
			"metadata": map[string]any{
				"invocationId": "build-1",
				"startedOn":    ociTestDate,
				"finishedOn":   ociTestDate,
			},
		},
	}
}

func writeReleaseFixture(
	t *testing.T,
	dist,
	architecture string,
	binary []byte,
	releaseTime time.Time,
) {
	t.Helper()
	versionName := strings.TrimPrefix(ociTestVersion, "v")
	root := "pgdrill_" + versionName + "_linux_" + architecture
	if err := writeTarGz(
		filepath.Join(dist, root+".tar.gz"),
		releaseTime,
		[]archiveEntry{{Name: root + "/pgdrill", Mode: 0o755, Body: binary}},
	); err != nil {
		t.Fatal(err)
	}
}

func writeOCITar(t *testing.T, archive string, files map[string][]byte) {
	t.Helper()
	file, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	writer := tar.NewWriter(file)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		data := files[name]
		if err := writer.WriteHeader(&tar.Header{
			Name: name,
			Mode: 0o444,
			Size: int64(len(data)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func marshalJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
