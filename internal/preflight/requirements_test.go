package preflight

import (
	"reflect"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/model"
)

func TestRequirementsForLocalDrill(t *testing.T) {
	cfg := config.Config{
		Provider: config.ProviderConfig{Type: model.ProviderWALG, Binary: "/opt/bin/wal-g"},
		Target: config.TargetConfig{
			Type:           model.RestoreTargetLocal,
			PostgresBinary: "/opt/pgsql/bin/postgres",
			PSQLBinary:     "/opt/pgsql/bin/psql",
		},
		Restore: config.RestoreConfig{VerifyBackup: config.VerifyBackupConfig{Enabled: true}},
		Probes: []config.ProbeConfig{
			{Preset: "smoke"},
			{Preset: "structural"},
		},
	}

	requirements, err := Requirements(cfg)
	if err != nil {
		t.Fatalf("build requirements: %v", err)
	}
	got := make(map[model.ToolType]Requirement, len(requirements))
	var recoveryPSQL Requirement
	for _, requirement := range requirements {
		got[requirement.Tool] = requirement
		if reflect.DeepEqual(requirement.Components, []string{"recovery.target"}) {
			recoveryPSQL = requirement
		}
	}
	for _, tool := range []model.ToolType{
		model.ToolWALG,
		model.ToolPostgres,
		model.ToolPGVerifyBackup,
		model.ToolPGIsReady,
		model.ToolPSQL,
		model.ToolPGAMCheck,
		model.ToolPGDump,
	} {
		if _, ok := got[tool]; !ok {
			t.Errorf("missing requirement for %q: %#v", tool, requirements)
		}
	}
	if len(got) != 7 {
		t.Fatalf("unexpected requirements %#v", requirements)
	}
	if got[model.ToolWALG].Binary != "/opt/bin/wal-g" || !reflect.DeepEqual(got[model.ToolWALG].Args, []string{"--version"}) {
		t.Fatalf("unexpected WAL-G requirement %#v", got[model.ToolWALG])
	}
	if got[model.ToolPostgres].Binary != "/opt/pgsql/bin/postgres" {
		t.Fatalf("unexpected postgres requirement %#v", got[model.ToolPostgres])
	}
	if recoveryPSQL.Binary != "/opt/pgsql/bin/psql" {
		t.Fatalf("unexpected recovery proof psql requirement %#v", recoveryPSQL)
	}
	if want := []string{"probe.pg_isready"}; !reflect.DeepEqual(got[model.ToolPGIsReady].Components, want) {
		t.Fatalf("expected duplicate preset tools to merge: got %#v want %#v", got[model.ToolPGIsReady].Components, want)
	}
	for tool, field := range map[model.ToolType]string{
		model.ToolWALG:           "provider.binary",
		model.ToolPostgres:       "target.postgres_binary",
		model.ToolPGVerifyBackup: "restore.verify_backup.binary",
		model.ToolPGIsReady:      "probes[].binary",
		model.ToolPSQL:           "probes[].binary",
		model.ToolPGAMCheck:      "probes[].binary",
		model.ToolPGDump:         "probes[].binary",
	} {
		if !reflect.DeepEqual(got[tool].BinaryConfigFields, []string{field}) {
			t.Errorf("%s config fields=%v, want %s", tool, got[tool].BinaryConfigFields, field)
		}
	}
	if !reflect.DeepEqual(recoveryPSQL.BinaryConfigFields, []string{"target.psql_binary"}) {
		t.Fatal("recovery client has no configuration reference")
	}
}

func TestRequirementsMergeBinaryConfigFieldsWithoutChangingCommandIdentity(t *testing.T) {
	cfg := config.Config{
		Provider: config.ProviderConfig{Type: model.ProviderWALG},
		Target:   config.TargetConfig{Type: model.RestoreTargetLocal},
		Probes: []config.ProbeConfig{
			{Type: model.ProbeSQL, Name: "first", Query: "select true"},
			{Type: model.ProbeSQL, Name: "second", Query: "select true"},
		},
	}
	requirements, err := Requirements(cfg)
	if err != nil {
		t.Fatal(err)
	}
	clients := 0
	for _, requirement := range requirements {
		if requirement.Tool != model.ToolPSQL {
			continue
		}
		clients++
		if !reflect.DeepEqual(requirement.BinaryConfigFields, []string{"target.psql_binary", "probes[].binary"}) ||
			!reflect.DeepEqual(requirement.Components, []string{"recovery.target", "probe.first", "probe.second"}) {
			t.Fatalf("merged requirement lost provenance: %#v", requirement)
		}
	}
	if clients != 1 {
		t.Fatalf("expected one psql command, got %d", clients)
	}

	requirements, err = Requirements(config.Config{Target: config.TargetConfig{Type: model.RestoreTargetKubernetes}})
	if err != nil {
		t.Fatal(err)
	}
	if len(requirements) != 1 || !reflect.DeepEqual(requirements[0].BinaryConfigFields, []string{"target.kubernetes.kubectl_binary"}) {
		t.Fatalf("unexpected Kubernetes config fields: %#v", requirements)
	}
}

func TestRequirementsKeepTargetAndProbePSQLContextsDistinct(t *testing.T) {
	cfg := config.Config{
		Provider: config.ProviderConfig{Type: model.ProviderWALG},
		Target: config.TargetConfig{
			Type:       model.RestoreTargetLocal,
			PSQLBinary: "/opt/pgsql/bin/psql",
			Env:        map[string]string{"PGAPPNAME": "pgdrill-target"},
		},
		Probes: []config.ProbeConfig{{
			Type:   model.ProbeSQL,
			Binary: "/opt/pgsql/bin/psql",
			Query:  "select 1",
		}},
	}

	requirements, err := Requirements(cfg)
	if err != nil {
		t.Fatalf("build requirements: %v", err)
	}
	psqlRequirements := make([]Requirement, 0, 2)
	for _, requirement := range requirements {
		if requirement.Tool == model.ToolPSQL {
			psqlRequirements = append(psqlRequirements, requirement)
		}
	}
	if len(psqlRequirements) != 2 {
		t.Fatalf("expected distinct target and probe psql requirements, got %#v", psqlRequirements)
	}
	if want := map[string]string{"PGAPPNAME": "pgdrill-target"}; !reflect.DeepEqual(psqlRequirements[0].Env, want) || len(psqlRequirements[1].Env) != 0 {
		t.Fatalf("unexpected psql execution environments %#v", psqlRequirements)
	}
}

func TestProviderVersionCommands(t *testing.T) {
	tests := []struct {
		provider model.ProviderType
		tool     model.ToolType
		binary   string
		args     []string
	}{
		{model.ProviderWALG, model.ToolWALG, "wal-g", []string{"--version"}},
		{model.ProviderBarman, model.ToolBarman, "barman", []string{"--version"}},
		{model.ProviderPGBackRest, model.ToolPGBackRest, "pgbackrest", []string{"version"}},
		{model.ProviderPGProbackup, model.ToolPGProbackup, "pg_probackup", []string{"version"}},
	}
	for _, test := range tests {
		t.Run(string(test.provider), func(t *testing.T) {
			requirement, err := providerRequirement(config.ProviderConfig{Type: test.provider})
			if err != nil {
				t.Fatalf("build provider requirement: %v", err)
			}
			if requirement.Tool != test.tool || requirement.Binary != test.binary || !reflect.DeepEqual(requirement.Args, test.args) {
				t.Fatalf("unexpected requirement %#v", requirement)
			}
		})
	}
}

func TestBarmanProviderProfilesCarryVersionConstraints(t *testing.T) {
	tests := []struct {
		name      string
		profile   string
		want      string
		wantLabel string
	}{
		{name: "default modern", want: ">=3.12.0,<4.0.0", wantLabel: "modern_json"},
		{name: "explicit modern", profile: "modern_json", want: ">=3.12.0,<4.0.0", wantLabel: "modern_json"},
		{name: "legacy 2.4", profile: "legacy_2_4_recovery_only", want: ">=2.4.0,<2.5.0", wantLabel: "legacy_2_4_recovery_only"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			requirement, err := providerRequirement(config.ProviderConfig{
				Type:          model.ProviderBarman,
				BarmanProfile: test.profile,
			})
			if err != nil {
				t.Fatalf("providerRequirement() error = %v", err)
			}
			if requirement.Version == nil || requirement.Version.String() != test.want || requirement.Version.Profile != test.wantLabel {
				t.Fatalf("providerRequirement() version = %#v", requirement.Version)
			}
		})
	}
}

func TestWALGVerifyScopesCarryVersionConstraints(t *testing.T) {
	tests := []struct {
		name      string
		enabled   bool
		scope     string
		want      string
		wantLabel string
	}{
		{name: "disabled"},
		{name: "default selected backup", enabled: true, want: ">=3.0.8,<4.0.0", wantLabel: "wal_verify.selected_backup"},
		{name: "explicit selected backup", enabled: true, scope: "selected_backup", want: ">=3.0.8,<4.0.0", wantLabel: "wal_verify.selected_backup"},
		{name: "current cluster", enabled: true, scope: "current_cluster", want: ">=3.0.7,<4.0.0", wantLabel: "wal_verify.current_cluster"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			requirement, err := providerRequirement(config.ProviderConfig{
				Type: model.ProviderWALG,
				WALVerify: config.WALVerifyConfig{
					Enabled: test.enabled,
					Scope:   test.scope,
				},
			})
			if err != nil {
				t.Fatalf("providerRequirement() error = %v", err)
			}
			if test.want == "" {
				if requirement.Version != nil {
					t.Fatalf("providerRequirement() version = %#v, want nil", requirement.Version)
				}
				return
			}
			if requirement.Version == nil || requirement.Version.String() != test.want || requirement.Version.Profile != test.wantLabel {
				t.Fatalf("providerRequirement() version = %#v", requirement.Version)
			}
		})
	}
}

func TestPGBackRestSelectiveVerifyCarriesMinimumVersionConstraint(t *testing.T) {
	tests := []struct {
		name    string
		enabled bool
	}{
		{name: "disabled"},
		{name: "enabled", enabled: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			requirement, err := providerRequirement(config.ProviderConfig{
				Type: model.ProviderPGBackRest,
				PGBackRestVerify: config.PGBackRestVerifyConfig{
					Enabled: test.enabled,
				},
			})
			if err != nil {
				t.Fatalf("providerRequirement() error = %v", err)
			}
			if !test.enabled {
				if requirement.Version != nil {
					t.Fatalf("disabled pgbackrest verify version = %#v, want nil", requirement.Version)
				}
				return
			}
			if requirement.Version == nil ||
				requirement.Version.Profile != "pgbackrest_verify.selected_backup" ||
				requirement.Version.String() != ">=2.55.0" ||
				requirement.Version.TokenIndex != 1 {
				t.Fatalf("enabled pgbackrest verify version = %#v", requirement.Version)
			}
			if version, err := requirement.Version.Check("pgBackRest 2.54.2"); err == nil || version != "2.54.2" {
				t.Fatalf("2.54 selective verify check = %q, %v; want rejection", version, err)
			}
			if version, err := requirement.Version.Check("pgBackRest 2.55.0"); err != nil || version != "2.55.0" {
				t.Fatalf("2.55 selective verify check = %q, %v; want pass", version, err)
			}
		})
	}
}

func TestMergeRequirementsKeepsDifferentVersionProfilesSeparate(t *testing.T) {
	base := Requirement{Tool: model.ToolBarman, Binary: "barman", Args: []string{"--version"}}
	modern, legacy := base, base
	modern.Version = &VersionConstraint{Profile: "modern_json", Minimum: "3.12.0", MaximumExclusive: "4.0.0"}
	legacy.Version = &VersionConstraint{Profile: "legacy_2_4_recovery_only", Minimum: "2.4.0", MaximumExclusive: "2.5.0"}

	if got := MergeRequirements([]Requirement{modern, legacy}); len(got) != 2 {
		t.Fatalf("MergeRequirements() = %#v, want two profile-specific requirements", got)
	}
}

func TestRequirementsForKubernetesTargetIgnoreConfiguredProvider(t *testing.T) {
	cfg := config.Config{
		Provider: config.ProviderConfig{
			Type:             model.ProviderBarman,
			PGBackRestVerify: config.PGBackRestVerifyConfig{Output: "invalid-and-unused"},
		},
		Target: config.TargetConfig{
			Type: model.RestoreTargetKubernetes,
			Kubernetes: config.KubernetesTargetConfig{
				KubectlBinary: "/opt/bin/kubectl",
			},
		},
		Probes: []config.ProbeConfig{{Type: model.ProbeSQL, Query: "select 1"}},
	}

	requirements, err := Requirements(cfg)
	if err != nil {
		t.Fatalf("build requirements: %v", err)
	}
	if len(requirements) != 1 {
		t.Fatalf("unexpected requirements %#v", requirements)
	}
	if requirements[0].Tool != model.ToolKubectl || requirements[0].Binary != "/opt/bin/kubectl" {
		t.Fatalf("unexpected kubectl requirement %#v", requirements[0])
	}
	if !reflect.DeepEqual(requirements[0].Args, []string{"version", "--client", "--output=json"}) {
		t.Fatalf("unexpected kubectl version args %#v", requirements[0].Args)
	}
	probeRequirements, err := ProbeRequirements(cfg.Probes)
	if err != nil {
		t.Fatalf("build probe requirements: %v", err)
	}
	if len(probeRequirements) != 1 || probeRequirements[0].Tool != model.ToolPSQL {
		t.Fatalf("unexpected probe requirements %#v", probeRequirements)
	}
}

func TestRequirementsRejectInvalidExecutionConfig(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.Config
		want string
	}{
		{
			name: "provider",
			cfg: config.Config{
				Provider: config.ProviderConfig{Type: model.ProviderBarman},
				Target:   config.TargetConfig{Type: model.RestoreTargetLocal},
			},
			want: "provider.server is required",
		},
		{
			name: "restore check",
			cfg: config.Config{
				Provider: config.ProviderConfig{Type: model.ProviderWALG},
				Target:   config.TargetConfig{Type: model.RestoreTargetLocal},
				Restore: config.RestoreConfig{VerifyBackup: config.VerifyBackupConfig{
					Format: "json",
				}},
			},
			want: "unsupported pg_verifybackup format",
		},
		{
			name: "pgbackrest archive checks",
			cfg: config.Config{
				Provider: config.ProviderConfig{
					Type: model.ProviderPGBackRest,
					PGBackRest: config.PGBackRestConfig{
						NoArchiveCheck:     true,
						NoArchiveModeCheck: true,
					},
				},
				Target: config.TargetConfig{Type: model.RestoreTargetLocal},
			},
			want: "no_archive_mode_check requires archive checks to remain enabled",
		},
		{
			name: "probe",
			cfg: config.Config{
				Provider: config.ProviderConfig{Type: model.ProviderWALG},
				Target:   config.TargetConfig{Type: model.RestoreTargetLocal},
				Probes:   []config.ProbeConfig{{Type: model.ProbePGDump, Mode: "custom"}},
			},
			want: "unsupported pg_dump mode",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Requirements(tt.cfg)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected error containing %q, got %v", tt.want, err)
			}
		})
	}
}

func TestRequirementsRejectUnsupportedTargetAndProbe(t *testing.T) {
	if _, err := Requirements(config.Config{Target: config.TargetConfig{Type: model.RestoreTargetContainer}}); err == nil {
		t.Fatal("expected container target error")
	}
	if _, err := Requirements(config.Config{
		Target: config.TargetConfig{Type: model.RestoreTargetKubernetes},
		Probes: []config.ProbeConfig{{Type: "future"}},
	}); err == nil {
		t.Fatal("expected unsupported probe error")
	}
}
