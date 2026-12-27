package cnpg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/r314tive/pgdrill/internal/artifact"
	"github.com/r314tive/pgdrill/internal/finalize"
	"github.com/r314tive/pgdrill/internal/model"
)

const (
	DefaultWaitTimeout  = 2 * time.Hour
	DefaultPollInterval = 5 * time.Second
	DefaultPostgresPort = 5432
)

type Client interface {
	CreateCluster(ctx context.Context, spec VerifyClusterSpec, manifest []byte) ([]model.EvidenceRecord, error)
	FindOwnedCluster(ctx context.Context, spec VerifyClusterSpec) (OwnedCluster, []model.EvidenceRecord, error)
	FindOwnedPVCs(ctx context.Context, spec VerifyClusterSpec) (OwnedPVCs, []model.EvidenceRecord, error)
	WaitForInstanceReady(ctx context.Context, spec VerifyClusterSpec, opts WaitOptions) (Instance, []model.EvidenceRecord, error)
	CaptureEvidence(ctx context.Context, spec VerifyClusterSpec, instance Instance, opts CaptureOptions) ([]model.EvidenceRecord, error)
	DeleteCluster(ctx context.Context, spec VerifyClusterSpec, owned OwnedCluster) ([]model.EvidenceRecord, error)
	DeletePVCs(
		ctx context.Context,
		spec VerifyClusterSpec,
		cluster OwnedCluster,
		owned OwnedPVCs,
	) ([]model.EvidenceRecord, error)
}

type OwnedCluster struct {
	Found          bool
	Name           string
	UID            string
	ContractDigest string
}

type OwnedPVC struct {
	Name             string
	UID              string
	OwnerClusterName string
	OwnerClusterUID  string
	ContractDigest   string
}

type OwnedPVCs struct {
	Items []OwnedPVC
}

type LifecycleOptions struct {
	WaitTimeout         time.Duration
	PollInterval        time.Duration
	CleanupPVC          bool
	CleanupOnFail       bool
	CaptureLogs         bool
	EventsTail          int
	PostgresLogTail     int
	FinalizationTimeout time.Duration
	Clock               func() time.Time
}

type WaitOptions struct {
	Timeout      time.Duration
	PollInterval time.Duration
	Cluster      OwnedCluster
}

type CaptureOptions struct {
	Reason          string
	EventsTail      int
	PostgresLogTail int
}

type Instance struct {
	PodName         string
	UID             string
	ClusterUID      string
	ContractDigest  string
	Host            string
	Port            int
	Database        string
	ConnString      string
	OperatorVersion string
}

type Controller struct {
	Spec      VerifyClusterSpec
	Client    Client
	Options   LifecycleOptions
	Artifacts artifact.Sink
	created   bool
	// created also tracks resources found during cleanup reconciliation.
	// Only a live CreateCluster call may grant a startup handoff.
	createPending    bool
	cleanupAttempted bool
	cluster          OwnedCluster
	instance         Instance
	artifactRefs     []model.ArtifactRef
}

func (c *Controller) Start(ctx context.Context) (model.RunningPostgres, []model.EvidenceRecord, error) {
	c.createPending = false
	if c.Client == nil {
		return model.RunningPostgres{}, nil, fmt.Errorf("cnpg client is required")
	}

	manifest, manifestArtifact, err := c.prepareManifestArtifact(ctx)
	if err != nil {
		return model.RunningPostgres{}, nil, err
	}
	contractDigest, err := c.Spec.ContractDigest()
	if err != nil {
		return model.RunningPostgres{}, nil, fmt.Errorf(
			"compute CNPG recovery contract digest: %w",
			err,
		)
	}

	manifestEvidence := c.runtimeEvidence("cnpg-manifest-render", map[string]string{
		"backup":              c.Spec.BackupName,
		"backup_id":           c.Spec.BackupID,
		"bytes":               strconv.Itoa(len(manifest)),
		"cluster":             c.Spec.Name,
		"full_recovery_job":   c.Spec.FullRecoveryJob,
		"instance_pod":        c.Spec.InstancePodName,
		"namespace":           c.Spec.Namespace,
		"ownership_id":        c.Spec.OwnershipID,
		"plugin":              c.Spec.PluginName,
		"plugin_version":      c.Spec.PluginVersion,
		"plugin_object_store": c.Spec.PluginObjectStore,
		"plugin_server_name":  c.Spec.PluginServerName,
		"source_cluster":      c.Spec.SourceCluster,
		"recovery_method":     string(c.Spec.RecoveryMethod),
		"recovery_source":     c.Spec.RecoverySource,
		"recovery_contract":   contractDigest,
		"storage_size":        c.Spec.StorageSize,
		"postgres_image":      c.Spec.ImageName,
		"target_port":         strconv.Itoa(DefaultPostgresPort),
	})
	manifestEvidence.ArtifactIDs = []string{manifestArtifact.ID}
	evidence := []model.EvidenceRecord{manifestEvidence}

	createEvidence, err := c.Client.CreateCluster(ctx, c.Spec, manifest)
	c.createPending = err == nil || createMayHaveSucceeded(createEvidence)
	evidence = append(evidence, createEvidence...)
	if err != nil {
		c.created = c.createPending
		if !c.created {
			return model.RunningPostgres{}, evidence, fmt.Errorf("create cnpg verify cluster: %w", err)
		}
		evidence, err = c.finalizeCreateFailure(ctx, evidence, err)
		return model.RunningPostgres{}, evidence, fmt.Errorf("create cnpg verify cluster: %w", err)
	}
	c.created = true

	cluster, clusterEvidence, err := c.Client.FindOwnedCluster(ctx, c.Spec)
	evidence = append(evidence, clusterEvidence...)
	if err != nil {
		evidence, err = c.finalizeStartFailure(ctx, evidence, err, "start-failed")
		return model.RunningPostgres{}, evidence, fmt.Errorf(
			"bind created CNPG verify cluster identity: %w",
			err,
		)
	}
	if !cluster.Found {
		bindErr := fmt.Errorf("created CNPG verify cluster is not observable by its recovery contract")
		evidence, err = c.finalizeStartFailure(ctx, evidence, bindErr, "start-failed")
		return model.RunningPostgres{}, evidence, fmt.Errorf(
			"bind created CNPG verify cluster identity: %w",
			err,
		)
	}
	c.cluster = cluster

	instance, waitEvidence, err := c.Client.WaitForInstanceReady(ctx, c.Spec, c.waitOptions())
	evidence = append(evidence, waitEvidence...)
	if err != nil {
		evidence, err = c.finalizeStartFailure(ctx, evidence, err, "start-failed")
		return model.RunningPostgres{}, evidence, fmt.Errorf("wait for cnpg verify cluster: %w", err)
	}

	if instance.PodName == "" {
		instance.PodName = c.Spec.InstancePodName
	}
	if instance.Port == 0 {
		instance.Port = DefaultPostgresPort
	}
	c.createPending = false
	c.instance = instance

	return model.RunningPostgres{
		ConnString: instance.ConnString,
		Host:       instance.Host,
		Port:       instance.Port,
	}, evidence, nil
}

func (c *Controller) prepareManifestArtifact(ctx context.Context) ([]byte, model.ArtifactRef, error) {
	if c.Artifacts == nil {
		return nil, model.ArtifactRef{}, fmt.Errorf("cnpg artifact sink is required")
	}
	manifest, err := c.Spec.ManifestYAML()
	if err != nil {
		return nil, model.ArtifactRef{}, err
	}
	metadata, err := model.NewArtifactMetadata(
		"application/yaml",
		model.ArtifactRetentionHistory,
		model.ArtifactRedactionNotRequired,
	)
	if err != nil {
		return nil, model.ArtifactRef{}, fmt.Errorf("classify cnpg manifest artifact: %w", err)
	}
	ref, err := c.Artifacts.Put(ctx, metadata, bytes.NewReader(manifest))
	if err != nil {
		return nil, model.ArtifactRef{}, fmt.Errorf("persist cnpg manifest artifact: %w", err)
	}
	c.artifactRefs = []model.ArtifactRef{ref}
	return manifest, ref, nil
}

func createMayHaveSucceeded(evidence []model.EvidenceRecord) bool {
	for i := len(evidence) - 1; i >= 0; i-- {
		if evidence[i].Command == nil {
			continue
		}
		return evidence[i].Command.ExitStatus.Started
	}
	return true
}

func (c *Controller) finalizeCreateFailure(ctx context.Context, evidence []model.EvidenceRecord, failure error) ([]model.EvidenceRecord, error) {
	if !c.Options.CleanupOnFail {
		return evidence, failure
	}
	cleanupCtx, cancel := finalize.Context(ctx, c.Options.FinalizationTimeout)
	cleanupEvidence, cleanupErr := c.cleanup(cleanupCtx)
	cancel()
	return append(evidence, cleanupEvidence...), errors.Join(failure, cleanupErr)
}

func (c *Controller) finalizeStartFailure(ctx context.Context, evidence []model.EvidenceRecord, failure error, reason string) ([]model.EvidenceRecord, error) {
	if c.Options.CaptureLogs {
		captureCtx, cancel := finalize.Context(ctx, c.Options.FinalizationTimeout)
		captureEvidence, captureErr := c.Client.CaptureEvidence(captureCtx, c.Spec, Instance{
			PodName: c.Spec.InstancePodName,
			Port:    DefaultPostgresPort,
		}, c.captureOptions(reason))
		cancel()
		evidence = append(evidence, captureEvidence...)
		failure = errors.Join(failure, captureErr)
	}
	if c.Options.CleanupOnFail {
		cleanupCtx, cancel := finalize.Context(ctx, c.Options.FinalizationTimeout)
		cleanupEvidence, cleanupErr := c.cleanup(cleanupCtx)
		cancel()
		evidence = append(evidence, cleanupEvidence...)
		failure = errors.Join(failure, cleanupErr)
	}
	return evidence, failure
}

func (c *Controller) Destroy(ctx context.Context) ([]model.EvidenceRecord, error) {
	if !c.created {
		return nil, nil
	}

	evidence := []model.EvidenceRecord{}
	var err error
	if c.Options.CaptureLogs {
		captureEvidence, captureErr := c.Client.CaptureEvidence(ctx, c.Spec, c.instance, c.captureOptions("destroy"))
		evidence = append(evidence, captureEvidence...)
		err = errors.Join(err, captureErr)
	}

	cleanupEvidence, cleanupErr := c.cleanup(ctx)
	evidence = append(evidence, cleanupEvidence...)
	err = errors.Join(err, cleanupErr)
	return evidence, err
}

func (c *Controller) cleanup(ctx context.Context) ([]model.EvidenceRecord, error) {
	c.createPending = false
	c.cleanupAttempted = true
	evidence := []model.EvidenceRecord{}

	clusterSnapshot, clusterObservationEvidence, clusterObservationErr := c.Client.FindOwnedCluster(ctx, c.Spec)
	evidence = append(evidence, clusterObservationEvidence...)
	if clusterObservationErr != nil {
		return evidence, fmt.Errorf("observe CNPG cluster before cleanup: %w", clusterObservationErr)
	}
	if c.cluster.Found && clusterSnapshot.Found && clusterSnapshot != c.cluster {
		return evidence, fmt.Errorf(
			"refuse CNPG cleanup: observed cluster identity changed after ownership was bound",
		)
	}
	if !c.cluster.Found && clusterSnapshot.Found {
		c.cluster = clusterSnapshot
	}

	if c.Options.CleanupPVC {
		_, pvcObservationEvidence, pvcObservationErr := c.Client.FindOwnedPVCs(ctx, c.Spec)
		evidence = append(evidence, pvcObservationEvidence...)
		if pvcObservationErr != nil {
			return evidence, fmt.Errorf("observe CNPG PVCs before cleanup: %w", pvcObservationErr)
		}
	}

	clusterEvidence, clusterErr := c.Client.DeleteCluster(ctx, c.Spec, clusterSnapshot)
	evidence = append(evidence, clusterEvidence...)
	if clusterErr != nil {
		return evidence, clusterErr
	}

	ownedCluster, observationEvidence, observationErr := c.Client.FindOwnedCluster(ctx, c.Spec)
	evidence = append(evidence, observationEvidence...)
	if observationErr != nil {
		return evidence, fmt.Errorf("confirm CNPG cluster cleanup: %w", observationErr)
	}
	if ownedCluster.Found {
		return evidence, fmt.Errorf("confirm CNPG cluster cleanup: owned cluster %q still exists", ownedCluster.Name)
	}

	if !c.Options.CleanupPVC {
		c.created = false
		return evidence, nil
	}

	ownedPVCs, pvcObservationEvidence, pvcObservationErr := c.Client.FindOwnedPVCs(ctx, c.Spec)
	evidence = append(evidence, pvcObservationEvidence...)
	if pvcObservationErr != nil {
		return evidence, fmt.Errorf("observe CNPG PVCs after cluster cleanup: %w", pvcObservationErr)
	}
	if len(ownedPVCs.Items) == 0 {
		c.created = false
		return evidence, nil
	}

	pvcEvidence, pvcErr := c.Client.DeletePVCs(ctx, c.Spec, c.cluster, ownedPVCs)
	evidence = append(evidence, pvcEvidence...)
	if pvcErr != nil {
		return evidence, pvcErr
	}

	ownedPVCs, pvcObservationEvidence, pvcObservationErr = c.Client.FindOwnedPVCs(ctx, c.Spec)
	evidence = append(evidence, pvcObservationEvidence...)
	if pvcObservationErr != nil {
		return evidence, fmt.Errorf("confirm CNPG PVC cleanup: %w", pvcObservationErr)
	}
	if len(ownedPVCs.Items) != 0 {
		return evidence, fmt.Errorf("confirm CNPG PVC cleanup: %d owned PVCs still exist", len(ownedPVCs.Items))
	}

	c.created = false
	return evidence, nil
}

func (c *Controller) waitOptions() WaitOptions {
	timeout := c.Options.WaitTimeout
	if timeout == 0 {
		timeout = DefaultWaitTimeout
	}
	poll := c.Options.PollInterval
	if poll == 0 {
		poll = DefaultPollInterval
	}
	return WaitOptions{
		Timeout:      timeout,
		PollInterval: poll,
		Cluster:      c.cluster,
	}
}

func (c *Controller) captureOptions(reason string) CaptureOptions {
	return CaptureOptions{
		Reason:          reason,
		EventsTail:      c.Options.EventsTail,
		PostgresLogTail: c.Options.PostgresLogTail,
	}
}

func (c *Controller) runtimeEvidence(operation string, attributes map[string]string) model.EvidenceRecord {
	now := time.Now().UTC()
	if c.Options.Clock != nil {
		now = c.Options.Clock().UTC()
	}
	attributes["operation"] = operation
	return model.EvidenceRecord{
		ID:          "cnpg:" + operation + ":" + now.Format(time.RFC3339Nano),
		Kind:        model.EvidenceRuntime,
		Source:      string(model.RestoreTargetKubernetes),
		CollectedAt: now,
		Attributes:  attributes,
	}
}
