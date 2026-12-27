package compatibility

import (
	"fmt"
	"sort"
	"strings"

	buildversion "github.com/r314tive/pgdrill/internal/version"
)

const CandidateAuditSchemaVersion = "pgdrill.compatibility-candidate-audit/v1"

type CandidateAudit struct {
	SchemaVersion string                       `json:"schema_version"`
	Profile       string                       `json:"profile"`
	Commit        string                       `json:"commit"`
	Version       string                       `json:"version"`
	FieldPoints   int                          `json:"field_points"`
	Providers     []CandidateComponentCoverage `json:"providers"`
	Targets       []CandidateComponentCoverage `json:"targets"`
	AutomatedGaps []CandidateAuditGap          `json:"automated_gaps"`
	ManualGates   []string                     `json:"manual_gates"`
}

type CandidateComponentCoverage struct {
	Implementation         string   `json:"implementation"`
	ImplementationVersions []string `json:"implementation_versions"`
	PostgreSQLVersions     []string `json:"postgresql_versions"`
	PostgreSQLMajors       []string `json:"postgresql_majors"`
	Platforms              []string `json:"platforms"`
	RecoveryTargets        []string `json:"recovery_targets"`
	Capabilities           []string `json:"capabilities"`
	FieldPoints            int      `json:"field_points"`
}

type CandidateAuditGap struct {
	Code      string `json:"code"`
	Component string `json:"component,omitempty"`
	Message   string `json:"message"`
}

func (m Matrix) AuditCandidate(commit, version string) (CandidateAudit, error) {
	if err := m.Validate(); err != nil {
		return CandidateAudit{}, err
	}
	if !gitCommitPattern.MatchString(commit) {
		return CandidateAudit{}, fmt.Errorf("candidate commit must be a full lowercase Git object id")
	}
	if err := buildversion.Validate(version); err != nil {
		return CandidateAudit{}, fmt.Errorf("candidate version: %w", err)
	}

	audit := CandidateAudit{
		SchemaVersion: CandidateAuditSchemaVersion,
		Profile:       "v1.0",
		Commit:        commit,
		Version:       version,
		ManualGates: []string{
			"two consecutive aggregate candidate runs prove every advertised latest and timestamp capability on unchanged release source and metadata",
			"published signed archives and OCI image with independently verified checksums, SBOM, and provenance",
			"independent technical review of the exact candidate",
			"one bounded external pilot with accepted recovery and cleanup claims",
		},
	}

	type accumulator struct {
		coverage               CandidateComponentCoverage
		implementationVersions map[string]struct{}
		postgresqlVersions     map[string]struct{}
		postgresqlMajors       map[string]struct{}
		platforms              map[string]struct{}
		recoveryTargets        map[string]struct{}
		capabilities           map[string]struct{}
	}
	providers := make(map[string]*accumulator)
	targets := make(map[string]*accumulator)
	for _, entry := range m.Entries {
		if entry.EvidenceLevel != EvidenceLevelField || len(entry.PGDrillCommits) != 1 ||
			entry.PGDrillCommits[0] != commit || len(entry.PGDrillVersions) != 1 ||
			entry.PGDrillVersions[0] != version {
			continue
		}
		audit.FieldPoints++
		destination := providers
		if entry.Component == ComponentTarget {
			destination = targets
		}
		current := destination[entry.Implementation]
		if current == nil {
			current = &accumulator{
				coverage:               CandidateComponentCoverage{Implementation: entry.Implementation},
				implementationVersions: make(map[string]struct{}),
				postgresqlVersions:     make(map[string]struct{}),
				postgresqlMajors:       make(map[string]struct{}),
				platforms:              make(map[string]struct{}),
				recoveryTargets:        make(map[string]struct{}),
				capabilities:           make(map[string]struct{}),
			}
			destination[entry.Implementation] = current
		}
		current.coverage.FieldPoints++
		addStrings(current.implementationVersions, entry.ImplementationVersions)
		addStrings(current.postgresqlVersions, entry.PostgreSQLVersions)
		for _, postgresVersion := range entry.PostgreSQLVersions {
			major, _, _ := strings.Cut(postgresVersion, ".")
			current.postgresqlMajors[major] = struct{}{}
		}
		addStrings(current.platforms, entry.Platforms)
		for _, target := range entry.RecoveryTargets {
			current.recoveryTargets[string(target)] = struct{}{}
		}
		addStrings(current.capabilities, entry.Capabilities)
	}

	finalize := func(source map[string]*accumulator) []CandidateComponentCoverage {
		result := make([]CandidateComponentCoverage, 0, len(source))
		for _, current := range source {
			current.coverage.ImplementationVersions = sortedVersions(current.implementationVersions)
			current.coverage.PostgreSQLVersions = sortedVersions(current.postgresqlVersions)
			current.coverage.PostgreSQLMajors = sortedVersions(current.postgresqlMajors)
			current.coverage.Platforms = sortedKeys(current.platforms)
			current.coverage.RecoveryTargets = sortedRecoveryTargets(current.recoveryTargets)
			current.coverage.Capabilities = sortedKeys(current.capabilities)
			result = append(result, current.coverage)
		}
		sort.Slice(result, func(i, j int) bool { return result[i].Implementation < result[j].Implementation })
		return result
	}
	audit.Providers = finalize(providers)
	audit.Targets = finalize(targets)

	if audit.FieldPoints == 0 {
		audit.AutomatedGaps = append(audit.AutomatedGaps, CandidateAuditGap{
			Code:    "candidate.no_field_evidence",
			Message: "the matrix contains no field evidence for this exact version and commit",
		})
	}
	for _, provider := range []string{"wal-g", "barman", "pgbackrest", "pg_probackup"} {
		coverage := providers[provider]
		if coverage == nil {
			audit.AutomatedGaps = append(audit.AutomatedGaps, CandidateAuditGap{
				Code:      "provider.missing",
				Component: provider,
				Message:   "no exact-candidate provider field evidence",
			})
			continue
		}
		for required, code := range map[string]string{
			"linux/amd64": "provider.linux_amd64_missing",
			"latest":      "provider.latest_missing",
			"timestamp":   "provider.timestamp_missing",
		} {
			set := coverage.platforms
			if required == "latest" || required == "timestamp" {
				set = coverage.recoveryTargets
			}
			if _, exists := set[required]; !exists {
				audit.AutomatedGaps = append(audit.AutomatedGaps, CandidateAuditGap{
					Code:      code,
					Component: provider,
					Message:   fmt.Sprintf("exact-candidate evidence does not include %s", required),
				})
			}
		}
		if len(coverage.postgresqlMajors) < 2 {
			audit.AutomatedGaps = append(audit.AutomatedGaps, CandidateAuditGap{
				Code:      "provider.postgresql_major_floor",
				Component: provider,
				Message:   "exact-candidate evidence covers fewer than two PostgreSQL majors",
			})
		}
	}
	if coverage := providers["wal-g"]; coverage == nil {
		// The provider.missing gap already explains the absent WAL-G campaign.
	} else if _, exists := coverage.capabilities["s3_compatible_object_storage"]; !exists {
		audit.AutomatedGaps = append(audit.AutomatedGaps, CandidateAuditGap{
			Code:      "provider.wal-g.s3_missing",
			Component: "wal-g",
			Message:   "exact-candidate evidence has no retained S3-compatible WAL-G observation",
		})
	}
	cnpg := targets["cnpg"]
	if cnpg == nil {
		audit.AutomatedGaps = append(audit.AutomatedGaps, CandidateAuditGap{
			Code:      "target.cnpg.missing",
			Component: "cnpg",
			Message:   "exact-candidate evidence has no retained CNPG target observation",
		})
	} else {
		requirements := []struct {
			value string
			code  string
			set   map[string]struct{}
		}{
			{value: "linux/amd64", code: "target.cnpg.linux_amd64_missing", set: cnpg.platforms},
			{value: "latest", code: "target.cnpg.latest_missing", set: cnpg.recoveryTargets},
			{value: "barman_cloud_plugin_recovery", code: "target.cnpg.plugin_missing", set: cnpg.capabilities},
			{value: "owned_cleanup", code: "target.cnpg.owned_cleanup_missing", set: cnpg.capabilities},
			{value: "post_backup_wal_replay", code: "target.cnpg.post_backup_wal_missing", set: cnpg.capabilities},
			{value: "post_restore_probes", code: "target.cnpg.probes_missing", set: cnpg.capabilities},
		}
		for _, requirement := range requirements {
			if _, exists := requirement.set[requirement.value]; !exists {
				audit.AutomatedGaps = append(audit.AutomatedGaps, CandidateAuditGap{
					Code:      requirement.code,
					Component: "cnpg",
					Message:   fmt.Sprintf("exact-candidate evidence does not include %s", requirement.value),
				})
			}
		}
	}
	sort.Slice(audit.AutomatedGaps, func(i, j int) bool {
		if audit.AutomatedGaps[i].Code != audit.AutomatedGaps[j].Code {
			return audit.AutomatedGaps[i].Code < audit.AutomatedGaps[j].Code
		}
		return audit.AutomatedGaps[i].Component < audit.AutomatedGaps[j].Component
	})
	return audit, nil
}

func RenderCandidateAuditText(audit CandidateAudit) string {
	var output strings.Builder
	fmt.Fprintf(&output, "Candidate  %s (%s)\n", audit.Version, audit.Commit)
	fmt.Fprintf(&output, "Profile    %s\n", audit.Profile)
	fmt.Fprintf(&output, "Evidence   %d exact field points\n", audit.FieldPoints)
	for _, provider := range audit.Providers {
		fmt.Fprintf(
			&output,
			"Provider   %-12s versions=%s postgres=%s platforms=%s targets=%s points=%d\n",
			provider.Implementation,
			strings.Join(provider.ImplementationVersions, ","),
			strings.Join(provider.PostgreSQLVersions, ","),
			strings.Join(provider.Platforms, ","),
			strings.Join(provider.RecoveryTargets, ","),
			provider.FieldPoints,
		)
	}
	for _, target := range audit.Targets {
		fmt.Fprintf(
			&output,
			"Target     %-12s versions=%s postgres=%s platforms=%s targets=%s points=%d\n",
			target.Implementation,
			strings.Join(target.ImplementationVersions, ","),
			strings.Join(target.PostgreSQLVersions, ","),
			strings.Join(target.Platforms, ","),
			strings.Join(target.RecoveryTargets, ","),
			target.FieldPoints,
		)
	}
	fmt.Fprintf(&output, "Gaps       %d automated\n", len(audit.AutomatedGaps))
	for _, gap := range audit.AutomatedGaps {
		component := ""
		if gap.Component != "" {
			component = " [" + gap.Component + "]"
		}
		fmt.Fprintf(&output, "- %s%s: %s\n", gap.Code, component, gap.Message)
	}
	output.WriteString("Manual gates\n")
	for _, gate := range audit.ManualGates {
		fmt.Fprintf(&output, "- %s\n", gate)
	}
	return output.String()
}
