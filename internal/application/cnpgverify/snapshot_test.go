package cnpgverify

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/r314tive/pgdrill/internal/config"
	"github.com/r314tive/pgdrill/internal/model"
)

func TestAssignedProbeUsesPreparedSnapshot(t *testing.T) {
	reportPath := filepath.Join(t.TempDir(), "report.json")
	cfg := config.Config{
		Cluster: config.ClusterConfig{Name: "source-db"},
		Target: config.TargetConfig{
			Type: model.RestoreTargetKubernetes,
			Kubernetes: config.KubernetesTargetConfig{
				Namespace:     "pgdrill-demo",
				KubectlBinary: "kubectl",
			},
			CNPG: config.CNPGTargetConfig{
				SourceCluster: "source-db",
				BackupName:    "source-db-backup-1",
				ImageName:     "ghcr.io/cloudnative-pg/postgresql:16",
			},
		},
		Recovery: config.RecoveryConfig{Target: model.RecoveryTargetLatest},
		Probes: []config.ProbeConfig{{
			Type:  model.ProbeSQL,
			Query: "select 1",
		}},
		Report: config.ReportConfig{Format: "json", Path: reportPath},
	}
	runner := &podCommandRunner{}
	s := Service{Runner: runner}
	opts := Options{DrillID: "audit", AttemptID: "one", ConfirmCreate: true}
	p, err := s.Prepare(cfg, opts)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.PrepareAssigned(cfg, opts, p.Spec())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Probes[0].Query = "select 2"
	q, err := s.Prepare(cfg, opts)
	if err != nil {
		t.Fatal(err)
	}
	if q.Spec().Digest() == a.Spec().Digest() {
		t.Fatal("missing digest change")
	}
	ctx := context.Background()
	r, _, err := a.engine.Resolver.Resolve(ctx, model.AttemptContext{Identity: model.AttemptIdentity{RunID: "audit", AttemptID: "one", SpecDigest: a.Spec().Digest()}, RecoveryTarget: a.Spec().Document().RecoveryTarget, Target: a.Spec().Document().Target.Spec})
	if err != nil {
		t.Fatal(err)
	}
	checks, err := r.Checks.Check(ctx, model.RunningPostgres{ConnString: "host=/controller/run dbname=postgres user=postgres"})
	if err != nil {
		t.Fatal(err)
	}
	args := runner.commands[len(runner.commands)-1].Args
	if !slices.Contains(args, "select 1") || slices.Contains(args, "select 2") {
		t.Fatalf("prepared SQL changed: %v", args)
	}
	if len(checks.Checks) == 0 {
		t.Fatal("missing probe checks")
	}
}
