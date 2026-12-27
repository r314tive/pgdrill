package preflight

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/r314tive/pgdrill/internal/adapters"
	"github.com/r314tive/pgdrill/internal/adapters/barman"
	"github.com/r314tive/pgdrill/internal/adapters/walg"
	"github.com/r314tive/pgdrill/internal/adapterutil"
	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/probes"
	"github.com/r314tive/pgdrill/internal/toolversion"
)

type VersionConstraint = toolversion.Constraint

type Requirement struct {
	Tool               model.ToolType
	Components         []string
	BinaryConfigFields []string
	Binary             string
	Args               []string
	Env                map[string]string
	WorkDir            string
	RedactValues       []string
	Version            *VersionConstraint
}

func Requirements(cfg config.Config) ([]Requirement, error) {
	requirements := make([]Requirement, 0, 8)
	includeProbeRequirements := true

	switch cfg.Target.Type {
	case model.RestoreTargetLocal:
		if err := adapters.ValidateConfig(cfg.Provider, cfg.Restore); err != nil {
			return nil, fmt.Errorf("validate provider config: %w", err)
		}
		provider, err := providerRequirement(cfg.Provider)
		if err != nil {
			return nil, err
		}
		requirements = append(requirements, provider)
		requirements = append(requirements, Requirement{
			Tool:               model.ToolPostgres,
			Components:         []string{"target.local"},
			BinaryConfigFields: []string{"target.postgres_binary"},
			Binary:             adapterutil.FirstNonEmpty(cfg.Target.PostgresBinary, "postgres"),
			Args:               []string{"--version"},
			Env:                adapterutil.CloneStringMap(cfg.Target.Env),
			RedactValues:       append([]string{}, cfg.Target.RedactValues...),
		})
		requirements = append(requirements, Requirement{
			Tool:               model.ToolPSQL,
			Components:         []string{"recovery.target"},
			BinaryConfigFields: []string{"target.psql_binary"},
			Binary:             adapterutil.FirstNonEmpty(cfg.Target.PSQLBinary, "psql"),
			Args:               []string{"--version"},
			Env:                adapterutil.CloneStringMap(cfg.Target.Env),
			RedactValues:       append([]string{}, cfg.Target.RedactValues...),
		})
		if cfg.Restore.VerifyBackup.Enabled {
			requirements = append(requirements, Requirement{
				Tool:               model.ToolPGVerifyBackup,
				Components:         []string{"restore.verify_backup"},
				BinaryConfigFields: []string{"restore.verify_backup.binary"},
				Binary:             adapterutil.FirstNonEmpty(cfg.Restore.VerifyBackup.Binary, "pg_verifybackup"),
				Args:               []string{"--version"},
				RedactValues: append(
					append([]string{}, cfg.Provider.RedactValues...),
					cfg.Restore.VerifyBackup.RedactValues...,
				),
			})
		}
	case model.RestoreTargetKubernetes:
		includeProbeRequirements = false
		requirements = append(requirements, Requirement{
			Tool:               model.ToolKubectl,
			Components:         []string{"target.kubernetes"},
			BinaryConfigFields: []string{"target.kubernetes.kubectl_binary"},
			Binary:             adapterutil.FirstNonEmpty(cfg.Target.Kubernetes.KubectlBinary, "kubectl"),
			Args:               []string{"version", "--client", "--output=json"},
			RedactValues: append(
				append([]string{}, cfg.Target.RedactValues...),
				cfg.Provider.RedactValues...,
			),
		})
	case model.RestoreTargetContainer:
		return nil, fmt.Errorf("restore target %q is not implemented", cfg.Target.Type)
	default:
		return nil, fmt.Errorf("unsupported restore target %q", cfg.Target.Type)
	}

	probeRequirements, err := ProbeRequirements(cfg.Probes)
	if err != nil {
		return nil, err
	}
	if includeProbeRequirements {
		requirements = append(requirements, probeRequirements...)
	}

	return MergeRequirements(requirements), nil
}

func ProbeRequirements(cfgs []config.ProbeConfig) ([]Requirement, error) {
	expandedProbes, err := probes.ResolveConfigs(cfgs)
	if err != nil {
		return nil, fmt.Errorf("validate probes: %w", err)
	}

	requirements := make([]Requirement, 0, len(expandedProbes))
	for _, probe := range expandedProbes {
		requirement, err := probeRequirement(probe)
		if err != nil {
			return nil, err
		}
		requirements = append(requirements, requirement)
	}
	return MergeRequirements(requirements), nil
}

// MergeRequirements deduplicates commands while retaining every component and
// configured redaction value that depends on each command.
func MergeRequirements(requirements []Requirement) []Requirement {
	merged := make([]Requirement, 0, len(requirements))
	indexes := map[string]int{}
	for _, requirement := range requirements {
		key := requirementExecutionKey(requirement)
		if index, ok := indexes[key]; ok {
			for _, component := range requirement.Components {
				merged[index].Components = appendUnique(merged[index].Components, component)
			}
			merged[index].RedactValues = appendUnique(merged[index].RedactValues, requirement.RedactValues...)
			merged[index].BinaryConfigFields = appendUnique(merged[index].BinaryConfigFields, requirement.BinaryConfigFields...)
			continue
		}
		indexes[key] = len(merged)
		merged = append(merged, requirement)
	}
	return merged
}

func providerRequirement(cfg config.ProviderConfig) (Requirement, error) {
	requirement := Requirement{
		Components:         []string{"provider." + string(cfg.Type)},
		BinaryConfigFields: []string{"provider.binary"},
		Env:                adapterutil.CloneStringMap(cfg.Env),
		WorkDir:            cfg.WorkDir,
		RedactValues:       append([]string{}, cfg.RedactValues...),
	}
	switch cfg.Type {
	case model.ProviderWALG:
		requirement.Tool = model.ToolWALG
		requirement.Binary = adapterutil.FirstNonEmpty(cfg.Binary, "wal-g")
		requirement.Args = []string{"--version"}
		if cfg.WALVerify.Enabled {
			scope := walg.WALVerifyScope(cfg.WALVerify.Scope).Normalized()
			switch scope {
			case walg.WALVerifyScopeSelectedBackup:
				constraint := toolversion.WALGSelectedBackupV6()
				requirement.Version = &constraint
			case walg.WALVerifyScopeCurrentCluster:
				requirement.Version = &VersionConstraint{
					Profile:          "wal_verify.current_cluster",
					Minimum:          "3.0.7",
					MaximumExclusive: "4.0.0",
					TokenIndex:       2,
				}
			default:
				return Requirement{}, fmt.Errorf("unsupported wal-g wal-verify scope %q", scope)
			}
		}
	case model.ProviderBarman:
		requirement.Tool = model.ToolBarman
		requirement.Binary = adapterutil.FirstNonEmpty(cfg.Binary, "barman")
		requirement.Args = []string{"--version"}
		profile := barman.Profile(cfg.BarmanProfile).Normalized()
		switch profile {
		case barman.ProfileModernJSON:
			requirement.Version = &VersionConstraint{
				Profile:          "modern_json",
				Minimum:          "3.12.0",
				MaximumExclusive: "4.0.0",
			}
		case barman.ProfileLegacy24RecoveryOnly:
			requirement.Version = &VersionConstraint{
				Profile:          "legacy_2_4_recovery_only",
				Minimum:          "2.4.0",
				MaximumExclusive: "2.5.0",
			}
		default:
			return Requirement{}, fmt.Errorf("unsupported barman profile %q", profile)
		}
	case model.ProviderPGBackRest:
		requirement.Tool = model.ToolPGBackRest
		requirement.Binary = adapterutil.FirstNonEmpty(cfg.Binary, "pgbackrest")
		requirement.Args = []string{"version"}
		if cfg.PGBackRestVerify.Enabled {
			requirement.Version = &VersionConstraint{
				Profile:    "pgbackrest_verify.selected_backup",
				Minimum:    "2.55.0",
				TokenIndex: 1,
			}
		}
	case model.ProviderPGProbackup:
		requirement.Tool = model.ToolPGProbackup
		requirement.Binary = adapterutil.FirstNonEmpty(cfg.Binary, "pg_probackup")
		requirement.Args = []string{"version"}
	default:
		return Requirement{}, fmt.Errorf("provider %q is not implemented", cfg.Type)
	}
	return requirement, nil
}

func probeRequirement(cfg config.ProbeConfig) (Requirement, error) {
	componentName := cfg.Name
	if componentName == "" {
		componentName = string(cfg.Type)
	}
	requirement := Requirement{
		Components:         []string{"probe." + componentName},
		BinaryConfigFields: []string{"probes[].binary"},
		RedactValues:       append([]string{}, cfg.RedactValues...),
	}
	switch cfg.Type {
	case model.ProbePGIsReady:
		requirement.Tool = model.ToolPGIsReady
		requirement.Binary = adapterutil.FirstNonEmpty(cfg.Binary, "pg_isready")
	case model.ProbeSQL:
		requirement.Tool = model.ToolPSQL
		requirement.Binary = adapterutil.FirstNonEmpty(cfg.Binary, "psql")
	case model.ProbeAMCheck:
		requirement.Tool = model.ToolPGAMCheck
		requirement.Binary = adapterutil.FirstNonEmpty(cfg.Binary, "pg_amcheck")
	case model.ProbePGDump:
		requirement.Tool = model.ToolPGDump
		requirement.Binary = adapterutil.FirstNonEmpty(cfg.Binary, "pg_dump")
	default:
		return Requirement{}, fmt.Errorf("probe %q is not implemented", cfg.Type)
	}
	requirement.Args = []string{"--version"}
	return requirement, nil
}

func requirementExecutionKey(requirement Requirement) string {
	var key strings.Builder
	appendIdentityField(&key, string(requirement.Tool))
	appendIdentityField(&key, requirement.Binary)
	appendIdentityField(&key, strconv.Itoa(len(requirement.Args)))
	for _, arg := range requirement.Args {
		appendIdentityField(&key, arg)
	}
	appendIdentityField(&key, requirement.WorkDir)
	if requirement.Version == nil {
		appendIdentityField(&key, "")
	} else {
		appendIdentityField(&key, requirement.Version.Profile)
		appendIdentityField(&key, requirement.Version.Minimum)
		appendIdentityField(&key, requirement.Version.MaximumExclusive)
		appendIdentityField(&key, strconv.Itoa(requirement.Version.TokenIndex))
	}

	envNames := make([]string, 0, len(requirement.Env))
	for name := range requirement.Env {
		envNames = append(envNames, name)
	}
	sort.Strings(envNames)
	appendIdentityField(&key, strconv.Itoa(len(envNames)))
	for _, name := range envNames {
		appendIdentityField(&key, name)
		appendIdentityField(&key, requirement.Env[name])
	}
	return key.String()
}

func appendIdentityField(key *strings.Builder, value string) {
	key.WriteString(strconv.Itoa(len(value)))
	key.WriteByte(':')
	key.WriteString(value)
}

func appendUnique(values []string, additions ...string) []string {
	seen := make(map[string]struct{}, len(values)+len(additions))
	for _, value := range values {
		seen[value] = struct{}{}
	}
	for _, value := range additions {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		values = append(values, value)
	}
	return values
}
