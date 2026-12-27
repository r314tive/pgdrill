package runinput

import (
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/runspec"
)

func TestNativeBuildsSecretFreeDeterministicSpec(t *testing.T) {
	firstConfig := nativeConfig()
	firstConfig.Provider.Env = map[string]string{
		"WALG_FILE_PREFIX": "/backups/production-main",
		"AWS_SECRET_KEY":   "first-secret",
	}
	firstConfig.Provider.RedactValues = []string{"first-secret"}
	firstConfig.Probes[0].Query = "select 'first-secret'"
	firstConfig.Probes[0].RedactValues = []string{"first-secret"}

	secondConfig := nativeConfig()
	secondConfig.Provider.Env = map[string]string{
		"AWS_SECRET_KEY":   "second-secret",
		"WALG_FILE_PREFIX": "/backups/production-main",
	}
	secondConfig.Provider.RedactValues = []string{"second-secret"}
	secondConfig.Probes[0].Query = "select 'second-secret'"
	secondConfig.Probes[0].RedactValues = []string{"second-secret"}

	first, err := Native(firstConfig, model.BackupSelection{})
	if err != nil {
		t.Fatalf("Native(first) error = %v", err)
	}
	second, err := Native(secondConfig, model.BackupSelection{})
	if err != nil {
		t.Fatalf("Native(second) error = %v", err)
	}
	if first.Digest() != second.Digest() {
		t.Fatalf("secret rotation changed spec digest: %q != %q", first.Digest(), second.Digest())
	}
	canonical := string(first.CanonicalJSON())
	for _, secret := range []string{"first-secret", "second-secret", "/backups/production-main"} {
		if strings.Contains(canonical, secret) {
			t.Fatalf("canonical spec leaked execution config value %q: %s", secret, canonical)
		}
	}
	document := first.Document()
	if document.BackupSelection.Type != model.BackupSelectionLatestAvailable {
		t.Fatalf("unexpected selection %#v", document.BackupSelection)
	}
	if len(document.ProbeProfile.Probes) != 1 || document.ProbeProfile.Probes[0].Name != "sql" {
		t.Fatalf("unexpected probe profile %#v", document.ProbeProfile)
	}
	if document.Policy.MaximumRTO != "30m0s" || !document.Policy.RequireRecoveryTarget || !document.Policy.RequireCleanup {
		t.Fatalf("unexpected policy %#v", document.Policy)
	}
}

func TestNativeDigestChangesWithNonSecretExecutionConfig(t *testing.T) {
	firstConfig := nativeConfig()
	firstConfig.Provider.Env = map[string]string{"WALG_FILE_PREFIX": "/backups/one"}
	secondConfig := nativeConfig()
	secondConfig.Provider.Env = map[string]string{"WALG_FILE_PREFIX": "/backups/two"}

	first, err := Native(firstConfig, model.BackupSelection{})
	if err != nil {
		t.Fatalf("Native(first) error = %v", err)
	}
	second, err := Native(secondConfig, model.BackupSelection{})
	if err != nil {
		t.Fatalf("Native(second) error = %v", err)
	}
	if first.Digest() == second.Digest() {
		t.Fatalf("repository location change did not change digest %q", first.Digest())
	}
}

func TestValidateResolvedIntentAcceptsResolverOwnedReferences(t *testing.T) {
	resolved, err := Native(nativeConfig(), model.BackupSelection{})
	if err != nil {
		t.Fatal(err)
	}
	assignedDocument := resolved.Document()
	assignedDocument.Source.Ref.ID = "fleet/source-a"
	assignedDocument.Source.Ref.Revision = "source-revision-7"
	assignedDocument.Target.Ref.ID = "pool-a/target-a"
	assignedDocument.Target.Ref.Revision = "target-revision-4"
	assignedDocument.ProbeProfile.Ref.ID = "probe-profile-a"
	assignedDocument.ProbeProfile.Ref.Revision = "probe-revision-3"
	assigned, err := runspec.New(assignedDocument)
	if err != nil {
		t.Fatal(err)
	}

	if err := ValidateResolvedIntent(assigned, resolved); err != nil {
		t.Fatalf("ValidateResolvedIntent() error = %v", err)
	}
}

func TestValidateResolvedIntentRejectsExecutableDrift(t *testing.T) {
	assigned, err := Native(nativeConfig(), model.BackupSelection{})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		edit func(*config.Config)
	}{
		{name: "cluster", edit: func(cfg *config.Config) { cfg.Cluster.Name = "different-cluster" }},
		{name: "recovery target", edit: func(cfg *config.Config) {
			cfg.Recovery = config.RecoveryConfig{Target: model.RecoveryTargetLSN, Value: "0/16B6C50"}
		}},
		{name: "policy", edit: func(cfg *config.Config) {
			cfg.Policy.MaximumRTO = config.Duration{Duration: time.Hour}
		}},
		{name: "probe", edit: func(cfg *config.Config) { cfg.Probes[0].Name = "different-probe" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := nativeConfig()
			test.edit(&cfg)
			resolved, err := Native(cfg, model.BackupSelection{})
			if err != nil {
				t.Fatal(err)
			}
			if err := ValidateResolvedIntent(assigned, resolved); err == nil ||
				!strings.Contains(err.Error(), "does not match") {
				t.Fatalf("ValidateResolvedIntent() error = %v", err)
			}
		})
	}
}

func TestValidateResolvedIntentRejectsZeroSpecs(t *testing.T) {
	if err := ValidateResolvedIntent(runspec.Spec{}, runspec.Spec{}); err == nil ||
		!strings.Contains(err.Error(), "assigned drill spec") {
		t.Fatalf("ValidateResolvedIntent() error = %v", err)
	}
}

func TestNativeDigestBindsSQLBooleanExpectation(t *testing.T) {
	withoutExpectation := nativeConfig()
	withExpectation := nativeConfig()
	withoutExpectation.Probes[0].Query = "select true"
	withExpectation.Probes[0].Query = "select true"
	withExpectation.Probes[0].ExpectTrue = true

	first, err := Native(withoutExpectation, model.BackupSelection{})
	if err != nil {
		t.Fatalf("Native(without expectation) error = %v", err)
	}
	second, err := Native(withExpectation, model.BackupSelection{})
	if err != nil {
		t.Fatalf("Native(with expectation) error = %v", err)
	}
	if first.Digest() == second.Digest() ||
		first.Document().ProbeProfile.Ref.Revision == second.Document().ProbeProfile.Ref.Revision {
		t.Fatalf("SQL expectation did not change immutable probe intent")
	}
}

func TestRunSpecsRejectCanonicalRedactionOverlap(t *testing.T) {
	const secret = "canonical-secret"

	t.Run("native", func(t *testing.T) {
		cfg := nativeConfig()
		cfg.Cluster.Name = "production-" + secret
		cfg.Target.RedactValues = []string{secret}

		_, err := Native(cfg, model.BackupSelection{})
		if err == nil || !strings.Contains(err.Error(), "canonical intent") {
			t.Fatalf("Native() error = %v", err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("Native() error leaked configured value: %v", err)
		}
	})

	t.Run("managed CNPG", func(t *testing.T) {
		cfg := managedConfig()
		cfg.Target.CNPG.SourceCluster = "source-" + secret
		cfg.Target.RedactValues = []string{secret}

		_, err := ManagedCNPG(cfg, true)
		if err == nil || !strings.Contains(err.Error(), "canonical intent") {
			t.Fatalf("ManagedCNPG() error = %v", err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("ManagedCNPG() error leaked configured value: %v", err)
		}
	})
}

func TestManagedCNPGCapturesDiscoveryOrExactSelection(t *testing.T) {
	cfg := managedConfig()
	latest, err := ManagedCNPG(cfg, true)
	if err != nil {
		t.Fatalf("ManagedCNPG(discover) error = %v", err)
	}
	latestDocument := latest.Document()
	if latestDocument.Mode != model.DrillModeManaged || latestDocument.Source.Ref.Driver != "cnpg" {
		t.Fatalf("unexpected managed spec %#v", latestDocument)
	}
	if latestDocument.BackupSelection.Type != model.BackupSelectionLatestAvailable {
		t.Fatalf("unexpected discovery selection %#v", latestDocument.BackupSelection)
	}

	cfg.Target.CNPG.BackupName = "backup-1"
	exact, err := ManagedCNPG(cfg, false)
	if err != nil {
		t.Fatalf("ManagedCNPG(exact) error = %v", err)
	}
	if got := exact.Document().BackupSelection; got.Type != model.BackupSelectionByID || got.BackupID != "cnpg:backup-1" {
		t.Fatalf("unexpected exact selection %#v", got)
	}
}

func TestManagedCNPGAcceptsExactPluginRecoveryContract(t *testing.T) {
	cfg := managedConfig()
	cfg.Target.CNPG.RecoveryMethod = config.CNPGRecoveryPlugin
	cfg.Target.CNPG.BackupName = "backup-plugin-1"
	cfg.Target.CNPG.BackupID = "20260707T010203"
	cfg.Target.CNPG.Plugin.ObjectStore = "source-db-backups"
	cfg.Target.CNPG.Plugin.ServerName = "source-db"

	spec, err := ManagedCNPG(cfg, false)
	if err != nil {
		t.Fatalf("ManagedCNPG(plugin) error = %v", err)
	}
	if got := spec.Document().BackupSelection; got.Type != model.BackupSelectionByID || got.BackupID != "cnpg:backup-plugin-1" {
		t.Fatalf("unexpected plugin selection %#v", got)
	}
	if spec.Document().Source.Ref.Driver != "cnpg" || spec.Document().Source.Ref.Revision == "" {
		t.Fatalf("unexpected source reference %#v", spec.Document().Source.Ref)
	}
}

func TestManagedCNPGRequiresConcreteSourceAndSelectionIntent(t *testing.T) {
	tests := []struct {
		name     string
		edit     func(*config.Config)
		discover bool
		want     string
	}{
		{name: "backup", edit: func(*config.Config) {}, want: "backup_name"},
		{name: "source", edit: func(c *config.Config) { c.Target.CNPG.SourceCluster = "" }, discover: true, want: "source_cluster"},
		{name: "namespace", edit: func(c *config.Config) { c.Target.Kubernetes.Namespace = "" }, discover: true, want: "namespace"},
		{name: "image", edit: func(c *config.Config) {
			c.Target.CNPG.BackupName = "backup"
			c.Target.CNPG.ImageName = ""
		}, want: "image_name"},
		{name: "plugin backup ID", edit: func(c *config.Config) {
			c.Target.CNPG.RecoveryMethod = config.CNPGRecoveryPlugin
			c.Target.CNPG.BackupName = "backup"
			c.Target.CNPG.Plugin.ObjectStore = "backups"
			c.Target.CNPG.Plugin.ServerName = "source-db"
		}, want: "backup_id"},
		{name: "plugin object store", edit: func(c *config.Config) {
			c.Target.CNPG.RecoveryMethod = config.CNPGRecoveryPlugin
			c.Target.CNPG.BackupName = "backup"
			c.Target.CNPG.BackupID = "20260707T010203"
			c.Target.CNPG.Plugin.ServerName = "source-db"
		}, want: "object_store"},
		{name: "recovery target", edit: func(c *config.Config) {
			c.Recovery = config.RecoveryConfig{Target: model.RecoveryTargetTimestamp, Value: "2026-07-21T00:00:00Z"}
		}, discover: true, want: "only recovery.target"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := managedConfig()
			tt.edit(&cfg)
			_, err := ManagedCNPG(cfg, tt.discover)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ManagedCNPG() error = %v, want %q", err, tt.want)
			}
		})
	}
}

func nativeConfig() config.Config {
	return config.Config{
		Cluster:  config.ClusterConfig{Name: "production-main"},
		Provider: config.ProviderConfig{Type: model.ProviderWALG},
		Target: config.TargetConfig{
			Type:    model.RestoreTargetLocal,
			WorkDir: "/var/tmp/pgdrill/production-main",
		},
		Recovery: config.RecoveryConfig{Target: model.RecoveryTargetLatest},
		Policy: config.PolicyConfig{
			MaximumRTO:            config.Duration{Duration: 30 * time.Minute},
			MaximumRPO:            config.Duration{Duration: 5 * time.Minute},
			MaximumBackupAge:      config.Duration{Duration: 24 * time.Hour},
			RequireRecoveryTarget: true,
			RequireCleanup:        true,
		},
		Probes: []config.ProbeConfig{{
			Type:  model.ProbeSQL,
			Query: "select 1",
		}},
	}
}

func managedConfig() config.Config {
	return config.Config{
		Cluster: config.ClusterConfig{Name: "source-db"},
		Target: config.TargetConfig{
			Type: model.RestoreTargetKubernetes,
			Kubernetes: config.KubernetesTargetConfig{
				Namespace: "pgdrill-demo",
			},
			CNPG: config.CNPGTargetConfig{
				SourceCluster: "source-db",
				ImageName:     "ghcr.io/cloudnative-pg/postgresql:17.5",
			},
		},
		Recovery: config.RecoveryConfig{Target: model.RecoveryTargetLatest},
		Policy: config.PolicyConfig{
			MaximumRTO:            config.Duration{Duration: 30 * time.Minute},
			MaximumRPO:            config.Duration{Duration: 5 * time.Minute},
			MaximumBackupAge:      config.Duration{Duration: 24 * time.Hour},
			RequireRecoveryTarget: true,
			RequireCleanup:        true,
		},
		Probes: []config.ProbeConfig{{
			Type:  model.ProbeSQL,
			Query: "select 1",
		}},
	}
}
