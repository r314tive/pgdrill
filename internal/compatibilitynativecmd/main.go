package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/r314tive/pgdrill/internal/compatibility"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("compatibility-retain-native", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var artifactRoot, artifactName, campaignID, definitionPath, matrixPath string
	var outputPath, repositoryRoot, runURL string
	var supplementalArtifactRoot, supplementalArtifactName, supplementalDefinitionPath string
	var supplementalRunURL string
	var standalone, write bool
	fs.StringVar(&artifactRoot, "artifact", "", "extracted GitHub Actions artifact root")
	fs.StringVar(&artifactName, "artifact-name", "", "GitHub Actions artifact name")
	fs.StringVar(&campaignID, "campaign", "", "stable lowercase campaign identifier")
	fs.StringVar(&definitionPath, "definition", "test/integration/native-matrix.tsv", "native matrix definition")
	fs.StringVar(&matrixPath, "matrix", "compatibility/matrix.yaml", "compatibility matrix path")
	fs.StringVar(&outputPath, "output", "", "repository-relative retained evidence directory")
	fs.StringVar(&repositoryRoot, "repository-root", ".", "repository root")
	fs.StringVar(&runURL, "run-url", "", "source GitHub Actions run URL")
	fs.StringVar(&supplementalArtifactRoot, "supplemental-artifact", "", "extracted candidate evidence artifact root")
	fs.StringVar(&supplementalArtifactName, "supplemental-artifact-name", "", "candidate evidence GitHub Actions artifact name")
	fs.StringVar(
		&supplementalDefinitionPath,
		"supplemental-definition",
		"test/integration/candidate-evidence.tsv",
		"candidate evidence definition",
	)
	fs.StringVar(&supplementalRunURL, "supplemental-run-url", "", "candidate evidence GitHub Actions run URL")
	fs.BoolVar(&standalone, "standalone", false, "write a self-contained candidate evidence overlay without changing the source matrix")
	fs.BoolVar(&write, "write", false, "write the bundle and update the matrix")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "compatibility-retain-native does not accept positional arguments")
		return 2
	}
	required := []struct {
		name  string
		value string
	}{
		{name: "-artifact", value: artifactRoot},
		{name: "-artifact-name", value: artifactName},
		{name: "-campaign", value: campaignID},
		{name: "-output", value: outputPath},
		{name: "-run-url", value: runURL},
	}
	for _, argument := range required {
		if strings.TrimSpace(argument.value) == "" {
			fmt.Fprintf(stderr, "compatibility-retain-native requires %s\n", argument.name)
			return 2
		}
	}
	supplementalArguments := []struct {
		name  string
		value string
	}{
		{name: "-supplemental-artifact", value: supplementalArtifactRoot},
		{name: "-supplemental-artifact-name", value: supplementalArtifactName},
		{name: "-supplemental-run-url", value: supplementalRunURL},
	}
	hasSupplemental := false
	for _, argument := range supplementalArguments {
		hasSupplemental = hasSupplemental || strings.TrimSpace(argument.value) != ""
	}
	if hasSupplemental {
		if !standalone {
			fmt.Fprintln(stderr, "candidate supplemental evidence is supported only with -standalone")
			return 2
		}
		for _, argument := range supplementalArguments {
			if strings.TrimSpace(argument.value) == "" {
				fmt.Fprintf(stderr, "combined candidate evidence requires %s\n", argument.name)
				return 2
			}
		}
		if supplementalRunURL != runURL {
			fmt.Fprintln(stderr, "native and supplemental evidence must come from the same GitHub Actions run")
			return 2
		}
	}

	root, err := filepath.Abs(repositoryRoot)
	if err != nil {
		fmt.Fprintf(stderr, "resolve repository root: %v\n", err)
		return 1
	}
	definitionPath = resolveFromRoot(root, definitionPath)
	supplementalDefinitionPath = resolveFromRoot(root, supplementalDefinitionPath)
	matrixPath = resolveFromRoot(root, matrixPath)
	outputAbsolute := resolveFromRoot(root, outputPath)
	bundleRef := ""
	if !standalone {
		bundleRef, err = filepath.Rel(root, outputAbsolute)
		if err != nil || bundleRef == ".." || strings.HasPrefix(bundleRef, ".."+string(filepath.Separator)) || filepath.IsAbs(bundleRef) {
			fmt.Fprintln(stderr, "retained output must remain inside the repository root")
			return 2
		}
		bundleRef = filepath.ToSlash(bundleRef)
	} else if hasSupplemental {
		bundleRef = "native"
	}

	definitionPayload, err := os.ReadFile(definitionPath)
	if err != nil {
		fmt.Fprintf(stderr, "read native matrix definition: %v\n", err)
		return 1
	}
	definition, err := compatibility.ParseNativeMatrixDefinition(definitionPayload)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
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
	if err := matrix.ValidateReferences(root); err != nil {
		fmt.Fprintf(stderr, "validate compatibility matrix references: %v\n", err)
		return 1
	}

	campaign, err := compatibility.LoadNativeCampaign(artifactRoot, definition)
	if err != nil {
		fmt.Fprintf(stderr, "load native campaign: %v\n", err)
		return 1
	}
	wantGoPayload, err := os.ReadFile(filepath.Join(root, ".go-version"))
	if err != nil {
		fmt.Fprintf(stderr, "read pinned Go version: %v\n", err)
		return 1
	}
	wantGo := "go" + strings.TrimSpace(string(wantGoPayload))
	if campaign.GoVersion != wantGo {
		fmt.Fprintf(stderr, "native campaign Go version %q does not match pinned %q\n", campaign.GoVersion, wantGo)
		return 1
	}
	bundle, err := compatibility.BuildNativeEvidenceBundle(
		campaign,
		matrix,
		campaignID,
		bundleRef,
		runURL,
		artifactName,
	)
	if err != nil {
		fmt.Fprintf(stderr, "build native evidence bundle: %v\n", err)
		return 1
	}
	supplementalCells := 0
	if hasSupplemental {
		supplementalDefinitionPayload, readErr := os.ReadFile(supplementalDefinitionPath)
		if readErr != nil {
			fmt.Fprintf(stderr, "read candidate evidence definition: %v\n", readErr)
			return 1
		}
		supplementalDefinition, parseErr := compatibility.ParseSupplementalMatrixDefinition(
			supplementalDefinitionPayload,
		)
		if parseErr != nil {
			fmt.Fprintf(stderr, "%v\n", parseErr)
			return 1
		}
		supplementalCampaign, loadErr := compatibility.LoadSupplementalCampaign(
			supplementalArtifactRoot,
			supplementalDefinition,
		)
		if loadErr != nil {
			fmt.Fprintf(stderr, "load candidate evidence campaign: %v\n", loadErr)
			return 1
		}
		if supplementalCampaign.Commit != campaign.Commit ||
			supplementalCampaign.Version != campaign.Version ||
			supplementalCampaign.Platform != campaign.Platform {
			fmt.Fprintln(stderr, "native and supplemental campaigns do not share one exact commit, version, and platform")
			return 1
		}
		if supplementalCampaign.GoVersion != wantGo {
			fmt.Fprintf(
				stderr,
				"candidate evidence campaign Go version %q does not match pinned %q\n",
				supplementalCampaign.GoVersion,
				wantGo,
			)
			return 1
		}
		supplementalBundle, buildErr := compatibility.BuildSupplementalEvidenceBundle(
			supplementalCampaign,
			matrix,
			campaignID,
			"supplemental",
			supplementalRunURL,
			supplementalArtifactName,
		)
		if buildErr != nil {
			fmt.Fprintf(stderr, "build candidate evidence bundle: %v\n", buildErr)
			return 1
		}
		bundle, err = compatibility.PrefixEvidenceBundleFiles("native", bundle)
		if err != nil {
			fmt.Fprintf(stderr, "prefix native evidence bundle: %v\n", err)
			return 1
		}
		supplementalBundle, err = compatibility.PrefixEvidenceBundleFiles(
			"supplemental",
			supplementalBundle,
		)
		if err != nil {
			fmt.Fprintf(stderr, "prefix candidate evidence bundle: %v\n", err)
			return 1
		}
		bundle, err = compatibility.MergeEvidenceBundles(bundle, supplementalBundle)
		if err != nil {
			fmt.Fprintf(stderr, "combine candidate evidence: %v\n", err)
			return 1
		}
		supplementalCells = len(supplementalCampaign.Cells)
	}
	var updated compatibility.Matrix
	var updatedPayload []byte
	if standalone {
		bundle, err = compatibility.MakeStandaloneNativeEvidenceBundle(campaign, bundle)
		if err != nil {
			fmt.Fprintf(stderr, "build standalone native evidence bundle: %v\n", err)
			return 1
		}
	} else {
		updated, err = compatibility.MergeNativeFieldEntries(matrix, bundle.Entries, campaign.ObservedAt)
		if err != nil {
			fmt.Fprintf(stderr, "%v\n", err)
			return 1
		}
		updatedPayload, err = compatibility.Marshal(updated)
		if err != nil {
			fmt.Fprintf(stderr, "encode compatibility matrix: %v\n", err)
			return 1
		}
	}

	fmt.Fprintf(
		stdout,
		"candidate campaign %s: %d native cells, %d supplemental cells, %d field entries, %s, %s\n",
		campaign.Commit,
		len(campaign.Cells),
		supplementalCells,
		len(bundle.Entries),
		campaign.Platform,
		campaign.Version,
	)
	if !write {
		if standalone {
			fmt.Fprintln(stdout, "dry run only; pass -write to package the standalone candidate evidence overlay")
		} else {
			fmt.Fprintln(stdout, "dry run only; pass -write to retain evidence and update the matrix")
		}
		return 0
	}

	if err := compatibility.WriteNativeEvidenceBundle(outputAbsolute, bundle); err != nil {
		fmt.Fprintf(stderr, "write native evidence bundle: %v\n", err)
		return 1
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(outputAbsolute)
		}
	}()
	if standalone {
		standalonePayload, readErr := os.ReadFile(filepath.Join(outputAbsolute, "matrix.yaml"))
		if readErr != nil {
			fmt.Fprintf(stderr, "read standalone compatibility matrix: %v\n", readErr)
			return 1
		}
		standaloneMatrix, parseErr := compatibility.Parse(standalonePayload)
		if parseErr != nil {
			fmt.Fprintf(stderr, "parse standalone compatibility matrix: %v\n", parseErr)
			return 1
		}
		if validateErr := standaloneMatrix.ValidateReferences(outputAbsolute); validateErr != nil {
			fmt.Fprintf(stderr, "validate standalone native evidence: %v\n", validateErr)
			return 1
		}
		committed = true
		fmt.Fprintf(stdout, "packaged standalone native evidence in %s\n", outputAbsolute)
		return 0
	}
	if err := updated.ValidateReferences(root); err != nil {
		fmt.Fprintf(stderr, "validate retained native evidence: %v\n", err)
		return 1
	}
	if err := writeFileAtomically(matrixPath, updatedPayload); err != nil {
		fmt.Fprintf(stderr, "write compatibility matrix: %v\n", err)
		return 1
	}
	committed = true
	fmt.Fprintf(stdout, "retained native evidence in %s and added %d matrix entries\n", bundleRef, len(bundle.Entries))
	return 0
}

func resolveFromRoot(root, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(root, filepath.Clean(path))
}

func writeFileAtomically(path string, payload []byte) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".compatibility-matrix-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := temporary.Chmod(info.Mode().Perm()); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(payload); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, path)
}
