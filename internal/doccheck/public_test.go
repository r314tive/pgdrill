package doccheck

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/r314tive/pgdrill/internal/compatibility"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/model"
	"gopkg.in/yaml.v3"
)

const (
	publicDocsSchema       = "pgdrill.public-docs/v2"
	publicDocsURL          = "https://pgcraft.tech/pgdrill/docs/"
	maxPublicDocFileBytes  = 2 << 20
	maxPublicDocsTotalSize = 16 << 20
	publicCLIStartMarker   = "<!-- public-cli-surface:start -->"
	publicCLIEndMarker     = "<!-- public-cli-surface:end -->"
	publicCompatStart      = "<!-- public-compatibility-summary:start -->"
	publicCompatEnd        = "<!-- public-compatibility-summary:end -->"
)

type publicDocsManifest struct {
	SchemaVersion    string         `yaml:"schema_version"`
	SiteURL          string         `yaml:"site_url"`
	DefaultLocale    string         `yaml:"default_locale"`
	DownloadVersions []string       `yaml:"download_versions"`
	Locales          []publicLocale `yaml:"locales"`
	Routes           []publicRoute  `yaml:"routes"`
	Assets           []string       `yaml:"assets"`
	ThemeOverrides   []string       `yaml:"theme_overrides"`
}

type publicLocale struct {
	Code       string `yaml:"code"`
	DocsDir    string `yaml:"docs_dir"`
	SiteDir    string `yaml:"site_dir"`
	SitePath   string `yaml:"site_path"`
	ConfigFile string `yaml:"config_file"`
}

type publicRoute struct {
	Path    string   `yaml:"path"`
	Sources []string `yaml:"sources"`
}

type publicMkDocsConfig struct {
	SiteURL  string        `yaml:"site_url"`
	DocsDir  string        `yaml:"docs_dir"`
	SiteDir  string        `yaml:"site_dir"`
	Strict   bool          `yaml:"strict"`
	Theme    publicTheme   `yaml:"theme"`
	Extra    publicExtra   `yaml:"extra"`
	ExtraCSS []string      `yaml:"extra_css"`
	Nav      []interface{} `yaml:"nav"`
}

type publicTheme struct {
	Language  string `yaml:"language"`
	CustomDir string `yaml:"custom_dir"`
}

type publicExtra struct {
	DocsBaseURL       string            `yaml:"docs_base_url"`
	CurrentLocalePath string            `yaml:"current_locale_path"`
	Alternates        []publicAlternate `yaml:"alternate"`
}

type publicAlternate struct {
	Name string `yaml:"name"`
	Link string `yaml:"link"`
	Lang string `yaml:"lang"`
	Path string `yaml:"path"`
}

type markdownShape struct {
	HeadingLevels    []int
	FenceLanguages   []string
	ExecutableBlocks []string
}

var (
	publicIPv4                 = regexp.MustCompile(`\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b`)
	publicCredentialAssignment = regexp.MustCompile(
		`(?i)(?:password|token|secret(?:_access)?_key)\s*[:=]\s*["']?[A-Za-z0-9/+_-]{8,}`,
	)
)

func TestPublicDocumentationBoundary(t *testing.T) {
	t.Parallel()

	root := repositoryRoot(t)
	manifest := loadPublicDocsManifest(t, filepath.Join(root, "docs", "public-docs-manifest.yaml"))
	if manifest.SchemaVersion != publicDocsSchema {
		t.Fatalf("unexpected public docs schema %q", manifest.SchemaVersion)
	}
	if manifest.SiteURL != publicDocsURL {
		t.Fatalf("unexpected public docs URL %q", manifest.SiteURL)
	}
	if manifest.DefaultLocale != "ru" {
		t.Fatalf("unexpected default locale %q", manifest.DefaultLocale)
	}

	routes := routeSet(t, manifest.Routes)
	assets := sliceSet(t, manifest.Assets, "")
	if len(routes) == 0 {
		t.Fatal("public documentation must contain at least one route")
	}
	checkFactSources(t, root, manifest.Routes)
	checkThemeOverrides(t, root, manifest.ThemeOverrides)

	locales := localeMap(t, manifest.Locales)
	for _, code := range []string{"ru", "en"} {
		locale, ok := locales[code]
		if !ok {
			t.Fatalf("public documentation is missing locale %q", code)
		}
		checkLocaleBoundary(t, root, manifest, locale, routes, assets)
	}
	if len(locales) != 2 {
		t.Fatalf("public documentation must contain exactly ru and en locales, got %v", sortedMapKeys(locales))
	}
	checkLocaleParity(t, root, locales["ru"], locales["en"], manifest.Routes, manifest.Assets)
}

func TestPublicDocumentationClaims(t *testing.T) {
	t.Parallel()

	root := repositoryRoot(t)
	manifest := loadPublicDocsManifest(t, filepath.Join(root, "docs", "public-docs-manifest.yaml"))
	locales := localeMap(t, manifest.Locales)

	wantCLI := "```text\n" + strings.Join([]string{
		"pgdrill run",
		"pgdrill doctor",
		"pgdrill version",
		"pgdrill sample-config",
		"pgdrill explain",
		"pgdrill catalog list",
		"pgdrill barman legacy-handoff",
		"pgdrill target manifest",
		"pgdrill target verify",
		"pgdrill plan validate",
		"pgdrill plan show",
		"pgdrill history list",
		"pgdrill history show",
		"pgdrill history import",
		"pgdrill history verify",
		"pgdrill history migrate",
		"pgdrill history prune",
		"pgdrill artifact verify",
		"pgdrill artifact gc",
		"pgdrill attempt reconcile",
		"pgdrill attempt recover",
		"pgdrill state inspect",
		"pgdrill archive digest",
		"pgdrill archive snapshot",
		"pgdrill marker probe",
		"pgdrill report show",
		"pgdrill report archive",
		"pgdrill report objects",
		"pgdrill report freshness",
		"pgdrill report metrics",
	}, "\n") + "\n```"

	matrixPayload, err := compatibility.ReadMatrixFile(filepath.Join(root, "compatibility", "matrix.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	matrix, err := compatibility.Parse(matrixPayload)
	if err != nil {
		t.Fatal(err)
	}
	summaries, err := matrix.FieldSummaries()
	if err != nil {
		t.Fatal(err)
	}

	for _, code := range []string{"ru", "en"} {
		locale := locales[code]
		cli := readPublicPage(t, root, locale, "reference/cli.md")
		if got := markedSection(t, cli, publicCLIStartMarker, publicCLIEndMarker); got != wantCLI {
			t.Errorf("%s CLI surface is stale:\n--- got ---\n%s\n--- want ---\n%s", code, got, wantCLI)
		}

		compatPage := readPublicPage(t, root, locale, "reference/compatibility.md")
		wantCompat := renderPublicCompatibilitySummary(code, summaries)
		if got := markedSection(t, compatPage, publicCompatStart, publicCompatEnd); got != wantCompat {
			t.Errorf("%s compatibility summary is stale:\n--- got ---\n%s\n--- want ---\n%s", code, got, wantCompat)
		}

		support := readPublicPage(t, root, locale, "reference/support.md")
		normalizedSupport := strings.Join(strings.Fields(support), " ")
		for _, fact := range []string{
			"pre-1.0",
			"Apache License 2.0",
			"Apache-2.0",
			"pgdrill Internal Use License 1.0",
			"v0.3.0-alpha.32",
			"PolyForm Noncommercial License 1.0.0",
			"1f394e034609f3da0d7d547f96ed89b803e2ad07",
			"tanswis42@gmail.com",
		} {
			if !strings.Contains(normalizedSupport, fact) {
				t.Errorf("%s support page is missing canonical fact %q", code, fact)
			}
		}

		configuration := readPublicPage(t, root, locale, "configuration.md")
		sample := singleFencedBlock(t, configuration, "yaml")
		cfg, err := config.Load(strings.NewReader(sample), "yaml")
		if err != nil {
			t.Errorf("%s public configuration example does not load: %v", code, err)
		} else if err := cfg.ValidateDrill(); err != nil {
			t.Errorf("%s public configuration example is not a valid drill config: %v", code, err)
		}

		installation := readPublicPage(t, root, locale, "installation.md")
		if !strings.Contains(installation, "checksums=\"pgdrill_${version}_checksums.txt\"") {
			t.Errorf("%s installation page does not use the aggregate release checksum", code)
		}
		if strings.Contains(installation, "pgdrill_<version>_linux_amd64_checksums.txt") {
			t.Errorf("%s installation page uses a nonexistent platform-specific general checksum", code)
		}
		if strings.Contains(installation, "sha256sum -c SHA256SUMS") {
			t.Errorf("%s installation page claims that a general archive contains an internal SHA256SUMS", code)
		}
		for _, fact := range []string{
			"PGDRILL_VERSION",
			"PGDRILL_COMMIT",
			"PGDRILL_PLATFORM",
			"pgdrill_${version}_checksums.sigstore.json",
			"--certificate-github-workflow-sha",
			"cosign verify-blob",
		} {
			if !strings.Contains(installation, fact) {
				t.Errorf("%s installation page is missing release fact %q", code, fact)
			}
		}

		scheduling := readPublicPage(t, root, locale, "operations/scheduling.md")
		if strings.Contains(scheduling, "-run-id cluster-a-weekly") {
			t.Errorf("%s scheduling page reuses one fixed run identity", code)
		}
	}
}

func TestDocumentationCurrentReportSchema(t *testing.T) {
	t.Parallel()

	root := repositoryRoot(t)
	for _, path := range []string{
		"docs/artifact-format.md",
		"docs/control-plane-roadmap.md",
		"docs/run-event-format.md",
	} {
		payload, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(payload), model.CurrentReportSchemaVersion) {
			t.Errorf("%s does not name current report schema %s", path, model.CurrentReportSchemaVersion)
		}
	}
}

func TestMakefileRunsEveryFuzzTarget(t *testing.T) {
	t.Parallel()

	root := repositoryRoot(t)
	makefile, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(filepath.Join(root, "internal"), func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		relativeDirectory, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		for _, declaration := range parsed.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Recv != nil || !strings.HasPrefix(function.Name.Name, "Fuzz") {
				continue
			}
			registration := fmt.Sprintf(
				"-fuzz='^%s$$' ./%s",
				function.Name.Name,
				filepath.ToSlash(relativeDirectory),
			)
			if !bytes.Contains(makefile, []byte(registration)) {
				t.Errorf("Makefile fuzz target is missing %s in ./%s", function.Name.Name, filepath.ToSlash(relativeDirectory))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func loadPublicDocsManifest(t *testing.T, path string) publicDocsManifest {
	t.Helper()
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(payload) > maxPublicDocFileBytes {
		t.Fatalf("public docs manifest exceeds %d bytes", maxPublicDocFileBytes)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(payload))
	decoder.KnownFields(true)
	var manifest publicDocsManifest
	if err := decoder.Decode(&manifest); err != nil {
		t.Fatalf("decode public docs manifest: %v", err)
	}
	var extra interface{}
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("public docs manifest must contain one YAML document: %v", err)
	}
	return manifest
}

func loadPublicMkDocsConfig(t *testing.T, path string) publicMkDocsConfig {
	t.Helper()
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config publicMkDocsConfig
	if err := yaml.Unmarshal(payload, &config); err != nil {
		t.Fatalf("decode public MkDocs config: %v", err)
	}
	return config
}

func localeMap(t *testing.T, locales []publicLocale) map[string]publicLocale {
	t.Helper()
	result := make(map[string]publicLocale, len(locales))
	for _, locale := range locales {
		if locale.Code == "" {
			t.Fatal("public locale code is required")
		}
		if _, exists := result[locale.Code]; exists {
			t.Fatalf("duplicate public locale %q", locale.Code)
		}
		result[locale.Code] = locale
	}
	return result
}

func routeSet(t *testing.T, routes []publicRoute) map[string]struct{} {
	t.Helper()
	paths := make(map[string]struct{}, len(routes))
	for _, route := range routes {
		addPublicPath(t, paths, route.Path, ".md")
	}
	return paths
}

func checkFactSources(t *testing.T, root string, routes []publicRoute) {
	t.Helper()
	for _, route := range routes {
		if len(route.Sources) == 0 {
			t.Errorf("public route %s has no canonical fact sources", route.Path)
			continue
		}
		seen := make(map[string]struct{}, len(route.Sources))
		for _, source := range route.Sources {
			if source == "" || filepath.IsAbs(source) || filepath.ToSlash(filepath.Clean(source)) != source ||
				source == "." || strings.HasPrefix(source, "../") {
				t.Errorf("public route %s has non-canonical fact source %q", route.Path, source)
				continue
			}
			if _, exists := seen[source]; exists {
				t.Errorf("public route %s repeats fact source %q", route.Path, source)
				continue
			}
			seen[source] = struct{}{}
			info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(source)))
			if err != nil {
				t.Errorf("public route %s fact source %q: %v", route.Path, source, err)
				continue
			}
			if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
				t.Errorf("public route %s fact source %q must be a regular non-symlink file", route.Path, source)
			}
		}
	}
}

func checkLocaleBoundary(
	t *testing.T,
	root string,
	manifest publicDocsManifest,
	locale publicLocale,
	routes, assets map[string]struct{},
) {
	t.Helper()
	want := make(map[string]struct{}, len(routes)+len(assets))
	for path := range routes {
		want[path] = struct{}{}
	}
	for path := range assets {
		if strings.EqualFold(filepath.Ext(path), ".md") {
			t.Fatalf("public asset %q must not be Markdown", path)
		}
		want[path] = struct{}{}
	}

	publicRoot := filepath.Join(root, filepath.FromSlash(locale.DocsDir))
	got := collectPublicFiles(t, publicRoot)
	assertSamePublicPaths(t, got, want)
	checkPublicPayloads(t, publicRoot, got)

	issues, err := CheckRepository(publicRoot)
	if err != nil {
		t.Fatalf("check %s public links: %v", locale.Code, err)
	}
	for _, issue := range issues {
		t.Errorf("%s:%s:%d: invalid public link %q: %s", locale.Code, issue.Source, issue.Line, issue.Destination, issue.Reason)
	}

	config := loadPublicMkDocsConfig(t, filepath.Join(root, filepath.FromSlash(locale.ConfigFile)))
	wantURL := manifest.SiteURL
	if locale.SitePath != "" {
		wantURL += strings.Trim(locale.SitePath, "/") + "/"
	}
	if config.SiteURL != wantURL || config.DocsDir != locale.DocsDir ||
		config.SiteDir != locale.SiteDir || !config.Strict || config.Theme.Language != locale.Code ||
		config.Theme.CustomDir != "docs/public-overrides" || config.Extra.DocsBaseURL != manifest.SiteURL ||
		config.Extra.CurrentLocalePath != locale.SitePath {
		t.Fatalf("unsafe %s public MkDocs boundary: %#v", locale.Code, config)
	}
	assertSamePublicPaths(t, collectNavPages(t, config.Nav), routes)
	assertSamePublicPaths(t, sliceSet(t, config.ExtraCSS, ""), assets)
	checkAlternates(t, config.Extra.Alternates)
}

func checkAlternates(t *testing.T, alternates []publicAlternate) {
	t.Helper()
	want := map[string]string{
		"ru": publicDocsURL,
		"en": publicDocsURL + "en/",
	}
	wantPath := map[string]string{"ru": "", "en": "en/"}
	if len(alternates) != len(want) {
		t.Fatalf("public language selector has %d entries, want %d", len(alternates), len(want))
	}
	seen := make(map[string]struct{}, len(alternates))
	for _, alternate := range alternates {
		if alternate.Name == "" {
			t.Error("public language selector name is required")
		}
		if _, exists := seen[alternate.Lang]; exists {
			t.Errorf("duplicate public language selector locale %q", alternate.Lang)
		}
		seen[alternate.Lang] = struct{}{}
		if alternate.Link != want[alternate.Lang] {
			t.Errorf("public language selector %q links to %q, want %q", alternate.Lang, alternate.Link, want[alternate.Lang])
		}
		if alternate.Path != wantPath[alternate.Lang] {
			t.Errorf("public language selector %q uses path %q, want %q", alternate.Lang, alternate.Path, wantPath[alternate.Lang])
		}
	}
}

func checkThemeOverrides(t *testing.T, root string, overrides []string) {
	t.Helper()
	want := sliceSet(t, overrides, "")
	if len(want) == 0 {
		t.Fatal("public documentation theme override allowlist is empty")
	}
	got := collectPublicFiles(t, filepath.Join(root, "docs", "public-overrides"))
	assertSamePublicPaths(t, got, want)
	checkPublicPayloads(t, filepath.Join(root, "docs", "public-overrides"), got)
}

func checkLocaleParity(
	t *testing.T,
	root string,
	ru, en publicLocale,
	routes []publicRoute,
	assets []string,
) {
	t.Helper()
	for _, asset := range assets {
		ruPayload := readLocaleFile(t, root, ru, asset)
		enPayload := readLocaleFile(t, root, en, asset)
		if !bytes.Equal(ruPayload, enPayload) {
			t.Errorf("localized asset %s differs between ru and en", asset)
		}
	}

	for _, route := range routes {
		ruPayload := readLocaleFile(t, root, ru, route.Path)
		enPayload := readLocaleFile(t, root, en, route.Path)
		ruShape := parseMarkdownShape(string(ruPayload))
		enShape := parseMarkdownShape(string(enPayload))
		if fmt.Sprint(ruShape.HeadingLevels) != fmt.Sprint(enShape.HeadingLevels) {
			t.Errorf("heading hierarchy differs for %s: ru=%v en=%v", route.Path, ruShape.HeadingLevels, enShape.HeadingLevels)
		}
		if fmt.Sprint(ruShape.FenceLanguages) != fmt.Sprint(enShape.FenceLanguages) {
			t.Errorf("code-fence sequence differs for %s: ru=%v en=%v", route.Path, ruShape.FenceLanguages, enShape.FenceLanguages)
		}
		if fmt.Sprint(ruShape.ExecutableBlocks) != fmt.Sprint(enShape.ExecutableBlocks) {
			t.Errorf("executable examples differ for %s", route.Path)
		}
		ruRunes, enRunes := utf8.RuneCount(ruPayload), utf8.RuneCount(enPayload)
		if ruRunes < 100 || enRunes < 100 {
			t.Errorf("localized page %s is unexpectedly short: ru=%d en=%d runes", route.Path, ruRunes, enRunes)
			continue
		}
		ratio := float64(enRunes) / float64(ruRunes)
		if ratio < 0.50 || ratio > 2.00 {
			t.Errorf("localized page %s has suspicious length ratio %.2f (ru=%d en=%d)", route.Path, ratio, ruRunes, enRunes)
		}
	}
}

func parseMarkdownShape(body string) markdownShape {
	var result markdownShape
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	inFence := false
	fenceLanguage := ""
	var block strings.Builder
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			if !inFence {
				inFence = true
				fenceLanguage = strings.TrimSpace(trimmed[3:])
				result.FenceLanguages = append(result.FenceLanguages, fenceLanguage)
				block.Reset()
				continue
			}
			if executableFence(fenceLanguage) {
				result.ExecutableBlocks = append(result.ExecutableBlocks, strings.TrimSpace(block.String()))
			}
			inFence = false
			fenceLanguage = ""
			continue
		}
		if inFence {
			block.WriteString(line)
			block.WriteByte('\n')
			continue
		}
		if level := headingLevel(line); level > 0 {
			result.HeadingLevels = append(result.HeadingLevels, level)
		}
	}
	return result
}

func singleFencedBlock(t *testing.T, body, language string) string {
	t.Helper()

	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	opener := "```" + language
	var blocks []string
	for index := 0; index < len(lines); index++ {
		if strings.TrimSpace(lines[index]) != opener {
			continue
		}
		var block strings.Builder
		for index = index + 1; index < len(lines) && strings.TrimSpace(lines[index]) != "```"; index++ {
			block.WriteString(lines[index])
			block.WriteByte('\n')
		}
		if index == len(lines) {
			t.Fatalf("unterminated %s code fence", language)
		}
		blocks = append(blocks, block.String())
	}
	if len(blocks) != 1 {
		t.Fatalf("document contains %d %s code blocks, want 1", len(blocks), language)
	}
	return blocks[0]
}

func executableFence(language string) bool {
	switch strings.ToLower(strings.TrimSpace(language)) {
	case "sh", "bash", "yaml", "json":
		return true
	default:
		return false
	}
}

func headingLevel(line string) int {
	for level := 1; level <= 6; level++ {
		prefix := strings.Repeat("#", level) + " "
		if strings.HasPrefix(line, prefix) {
			return level
		}
	}
	return 0
}

func markedSection(t *testing.T, body, startMarker, endMarker string) string {
	t.Helper()
	if strings.Count(body, startMarker) != 1 || strings.Count(body, endMarker) != 1 {
		t.Fatalf("document must contain exactly one %s/%s marker pair", startMarker, endMarker)
	}
	start := strings.Index(body, startMarker) + len(startMarker)
	end := strings.Index(body, endMarker)
	if start > end {
		t.Fatalf("marker %s appears after %s", startMarker, endMarker)
	}
	return strings.TrimSpace(body[start:end])
}

func renderPublicCompatibilitySummary(locale string, summaries []compatibility.FieldSummary) string {
	var output strings.Builder
	if locale == "ru" {
		output.WriteString("| Адаптер или target | Точные версии implementation | Точные версии PostgreSQL | Платформы | Recovery targets | Field points | Последнее наблюдение |\n")
	} else {
		output.WriteString("| Adapter or target | Exact implementation versions | Exact PostgreSQL versions | Platforms | Recovery targets | Field points | Last observed |\n")
	}
	output.WriteString("| --- | --- | --- | --- | --- | ---: | --- |\n")
	for _, summary := range summaries {
		fmt.Fprintf(
			&output,
			"| %s | %s | %s | %s | %s | %d | %s |\n",
			publicSummaryName(summary),
			publicCodeList(summary.ImplementationVersions),
			publicCodeList(summary.PostgreSQLVersions),
			publicCodeList(summary.Platforms),
			publicCodeList(summary.RecoveryTargets),
			summary.FieldPoints,
			summary.LastObservedAt,
		)
	}
	return strings.TrimSpace(output.String())
}

func publicSummaryName(summary compatibility.FieldSummary) string {
	switch string(summary.Component) + "/" + summary.Implementation {
	case "provider/wal-g":
		return "WAL-G provider"
	case "provider/barman":
		return "Barman provider"
	case "provider/pgbackrest":
		return "pgBackRest provider"
	case "provider/pg_probackup":
		return "pg_probackup provider"
	case "target/cnpg":
		return "CloudNativePG target"
	default:
		return summary.Implementation + " " + string(summary.Component)
	}
}

func publicCodeList(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = "`" + value + "`"
	}
	return strings.Join(quoted, ", ")
}

func readPublicPage(t *testing.T, root string, locale publicLocale, route string) string {
	t.Helper()
	return string(readLocaleFile(t, root, locale, route))
}

func readLocaleFile(t *testing.T, root string, locale publicLocale, path string) []byte {
	t.Helper()
	payload, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(locale.DocsDir), filepath.FromSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func addPublicPath(t *testing.T, paths map[string]struct{}, path, requiredExtension string) {
	t.Helper()
	if path == "" || filepath.IsAbs(path) || filepath.ToSlash(filepath.Clean(path)) != path ||
		path == "." || strings.HasPrefix(path, "../") {
		t.Fatalf("non-canonical public path %q", path)
	}
	if requiredExtension != "" && !strings.EqualFold(filepath.Ext(path), requiredExtension) {
		t.Fatalf("public path %q must use %s", path, requiredExtension)
	}
	if _, exists := paths[path]; exists {
		t.Fatalf("duplicate public path %q", path)
	}
	paths[path] = struct{}{}
}

func collectPublicFiles(t *testing.T, root string) map[string]struct{} {
	t.Helper()
	paths := make(map[string]struct{})
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("public documentation must not contain symlink %s", path)
		}
		if entry.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("public documentation contains non-regular file %s", path)
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		paths[filepath.ToSlash(relative)] = struct{}{}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func checkPublicPayloads(t *testing.T, root string, paths map[string]struct{}) {
	t.Helper()
	var total int
	for path := range paths {
		payload, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		if len(payload) > maxPublicDocFileBytes {
			t.Errorf("public file %s exceeds %d bytes", path, maxPublicDocFileBytes)
		}
		total += len(payload)
		body := string(payload)
		for _, forbidden := range []string{
			"/Users/", "_repos_personal", ".notes/", "BEGIN PRIVATE KEY",
			"BEGIN OPENSSH PRIVATE KEY", "ssh-rsa ", "TODO", "TBD",
		} {
			if strings.Contains(body, forbidden) {
				t.Errorf("public file %s contains forbidden literal %q", path, forbidden)
			}
		}
		if publicIPv4.MatchString(body) {
			t.Errorf("public file %s contains a raw IPv4 address", path)
		}
		if publicCredentialAssignment.MatchString(body) {
			t.Errorf("public file %s contains a credential-like assignment", path)
		}
	}
	if total > maxPublicDocsTotalSize {
		t.Fatalf("public documentation exceeds %d total bytes", maxPublicDocsTotalSize)
	}
}

func collectNavPages(t *testing.T, nav []interface{}) map[string]struct{} {
	t.Helper()
	paths := make(map[string]struct{})
	var walk func(interface{})
	walk = func(value interface{}) {
		switch typed := value.(type) {
		case string:
			if strings.EqualFold(filepath.Ext(typed), ".md") {
				addPublicPath(t, paths, typed, ".md")
			}
		case []interface{}:
			for _, child := range typed {
				walk(child)
			}
		case map[string]interface{}:
			for _, child := range typed {
				walk(child)
			}
		default:
			t.Fatalf("unsupported MkDocs nav value %T", value)
		}
	}
	walk(nav)
	return paths
}

func sliceSet(t *testing.T, values []string, extension string) map[string]struct{} {
	t.Helper()
	paths := make(map[string]struct{}, len(values))
	for _, value := range values {
		addPublicPath(t, paths, value, extension)
	}
	return paths
}

func assertSamePublicPaths(t *testing.T, got, want map[string]struct{}) {
	t.Helper()
	var missing, unexpected []string
	for path := range want {
		if _, exists := got[path]; !exists {
			missing = append(missing, path)
		}
	}
	for path := range got {
		if _, exists := want[path]; !exists {
			unexpected = append(unexpected, path)
		}
	}
	sort.Strings(missing)
	sort.Strings(unexpected)
	if len(missing) > 0 || len(unexpected) > 0 {
		t.Fatalf("public path mismatch: missing=%v unexpected=%v", missing, unexpected)
	}
}

func sortedMapKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
