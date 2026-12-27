package doccheck

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

var (
	publishedVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$`)
	downloadVersion  = regexp.MustCompile(`https://pgcraft\.tech/pgdrill/downloads/(v[0-9A-Za-z.+-]+)/`)
	imageVersion     = regexp.MustCompile(`ghcr\.io/r314tive/pgdrill(?:-public)?:(v[0-9][0-9A-Za-z.+-]*)`)
)

func unlistedDistributionVersions(body string, allowed map[string]bool) []string {
	var result []string
	for _, pattern := range []*regexp.Regexp{downloadVersion, imageVersion} {
		for _, match := range pattern.FindAllStringSubmatch(body, -1) {
			if !allowed[match[1]] {
				result = append(result, match[1])
			}
		}
	}
	return result
}

func TestDocumentationDistributionLinks(t *testing.T) {
	t.Parallel()
	root := repositoryRoot(t)
	manifest := loadPublicDocsManifest(t, filepath.Join(root, "docs", "public-docs-manifest.yaml"))
	allowed := make(map[string]bool)
	for _, version := range manifest.DownloadVersions {
		if !publishedVersion.MatchString(version) || allowed[version] {
			t.Fatalf("invalid or duplicate published download version %q", version)
		}
		allowed[version] = true
	}
	paths := []string{"README.md", "docs/container-image.md"}
	for _, locale := range manifest.Locales {
		for _, route := range manifest.Routes {
			paths = append(paths, filepath.Join(locale.DocsDir, route.Path))
		}
	}
	for _, path := range paths {
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		if versions := unlistedDistributionVersions(string(data), allowed); len(versions) != 0 {
			t.Errorf("%s advertises unlisted distributions: %v", path, versions)
		}
	}
}

func TestDistributionLinkDetection(t *testing.T) {
	t.Parallel()
	allowed := map[string]bool{"v1.2.3": true}
	for _, tc := range []struct {
		body string
		want int
	}{
		{"https://pgcraft.tech/pgdrill/downloads/v1.2.3/checksums.txt", 0},
		{"https://pgcraft.tech/pgdrill/downloads/v1.2.4-rc.1/checksums.txt", 1},
		{"ghcr.io/r314tive/pgdrill:v1.2.4-rc.1", 1},
		{"ghcr.io/r314tive/pgdrill-public:v1.2.4-rc.1", 1},
		{"https://pgcraft.tech/pgdrill/downloads/v${version}/$archive", 0},
		{"Candidate v1.2.4-rc.1 is not published.", 0},
	} {
		if got := len(unlistedDistributionVersions(tc.body, allowed)); got != tc.want {
			t.Errorf("%q: got %d unlisted versions, want %d", tc.body, got, tc.want)
		}
	}
}

func TestInstallationArchiveVerification(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("installation examples require a POSIX shell")
	}
	for _, tool := range []string{"sh", "awk", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("documentation verification needs %s: %v", tool, err)
		}
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		if _, err := exec.LookPath("shasum"); err != nil {
			t.Fatal("documentation verification needs sha256sum or shasum")
		}
	}
	t.Parallel()
	root := repositoryRoot(t)
	manifest := loadPublicDocsManifest(t, filepath.Join(root, "docs", "public-docs-manifest.yaml"))
	for _, locale := range manifest.Locales {
		page := readPublicPage(t, root, locale, "installation.md")
		var script string
		for _, block := range parseMarkdownShape(page).ExecutableBlocks {
			if strings.Contains(block, `tar -xzf "$archive"`) {
				if script != "" {
					t.Fatal("multiple archive verification blocks")
				}
				script = block
			}
		}
		if script == "" {
			t.Fatal("missing archive verification block")
		}
		for _, name := range []string{
			"valid", "damaged_archive", "empty_manifest", "duplicate_checksum",
			"wrong_filename", "missing_manifest", "missing_archive", "invalid_checksum",
			"wrong_version", "wrong_commit", "missing_version", "missing_commit", "missing_platform",
			"invalid_version", "invalid_commit", "invalid_platform", "existing_directory",
			"dangling_directory", "shasum_fallback",
		} {
			t.Run(locale.Code+"/"+name, func(t *testing.T) {
				runArchiveVerificationCase(t, script, name)
			})
		}
	}
}

func runArchiveVerificationCase(t *testing.T, script, name string) {
	t.Helper()
	const version = "0.3.0-test"
	commit := strings.Repeat("a", 40)
	dir := t.TempDir()
	base := "pgdrill_" + version + "_linux_amd64"
	archive := base + ".tar.gz"
	marker := filepath.Join(dir, "binary-ran")
	identityVersion, identityCommit := version, commit
	if name == "wrong_version" {
		identityVersion = "0.3.0-other"
	}
	if name == "wrong_commit" {
		identityCommit = strings.Repeat("b", 40)
	}
	binary := fmt.Sprintf("#!/bin/sh\nprintf ran >\"$PGDRILL_TEST_MARKER\"\nprintf '%%s\\n' 'pgdrill v%s (%s, 2026-09-08T00:00:00Z)'\n", identityVersion, identityCommit)
	var payload bytes.Buffer
	gz := gzip.NewWriter(&payload)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: base + "/pgdrill", Mode: 0700, Size: int64(len(binary)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(binary)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	archiveBytes := payload.Bytes()
	checksums := fmt.Sprintf("%x  %s\n", sha256.Sum256(archiveBytes), archive)
	values := map[string]string{
		"PGDRILL_VERSION": version, "PGDRILL_COMMIT": commit,
		"PGDRILL_PLATFORM": "linux_amd64", "PGDRILL_TEST_MARKER": marker,
	}
	switch name {
	case "damaged_archive":
		archiveBytes = append(archiveBytes, 'x')
	case "empty_manifest":
		checksums = ""
	case "duplicate_checksum":
		checksums += checksums
	case "wrong_filename":
		checksums = strings.ReplaceAll(checksums, archive, archive+".other")
	case "invalid_checksum":
		checksums = strings.Repeat("z", 64) + "  " + archive + "\n"
	case "missing_version":
		delete(values, "PGDRILL_VERSION")
	case "missing_commit":
		delete(values, "PGDRILL_COMMIT")
	case "missing_platform":
		delete(values, "PGDRILL_PLATFORM")
	case "invalid_version":
		values["PGDRILL_VERSION"] = "../elsewhere"
	case "invalid_commit":
		values["PGDRILL_COMMIT"] = "not-a-commit"
	case "invalid_platform":
		values["PGDRILL_PLATFORM"] = "../elsewhere"
	case "existing_directory":
		if err := os.Mkdir(filepath.Join(dir, base), 0700); err != nil {
			t.Fatal(err)
		}
	case "dangling_directory":
		if err := os.Symlink("absent", filepath.Join(dir, base)); err != nil {
			t.Fatal(err)
		}
	case "shasum_fallback":
		bin := filepath.Join(dir, "tools")
		if err := os.Mkdir(bin, 0700); err != nil {
			t.Fatal(err)
		}
		for _, tool := range []string{"sh", "awk", "tar", "shasum", "gzip"} {
			path, err := exec.LookPath(tool)
			if err != nil {
				t.Skipf("fallback requires %s: %v", tool, err)
			}
			if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
				t.Fatal(err)
			}
		}
		values["PATH"] = bin
	}
	if name != "missing_archive" {
		if err := os.WriteFile(filepath.Join(dir, archive), archiveBytes, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if name != "missing_manifest" {
		if err := os.WriteFile(filepath.Join(dir, "pgdrill_"+version+"_checksums.txt"), []byte(checksums), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Dir = dir
	for _, value := range os.Environ() {
		key, _, _ := strings.Cut(value, "=")
		if _, replaced := values[key]; !replaced && !strings.HasPrefix(key, "PGDRILL_") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	for key, value := range values {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("verification did not finish: %v\n%s", ctx.Err(), output)
	}
	wantPass := name == "valid" || name == "shasum_fallback"
	if (err == nil) != wantPass {
		t.Fatalf("verification error = %v, want success %v:\n%s", err, wantPass, output)
	}
	wantExecuted := wantPass || name == "wrong_version" || name == "wrong_commit"
	_, markerErr := os.Stat(marker)
	if (markerErr == nil) != wantExecuted {
		t.Fatalf("binary execution = %v, want %v", markerErr == nil, wantExecuted)
	}
	_, extractedErr := os.Stat(filepath.Join(dir, base, "pgdrill"))
	if (extractedErr == nil) != wantExecuted {
		t.Fatalf("extraction = %v, want %v", extractedErr == nil, wantExecuted)
	}
}
