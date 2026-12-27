// Package inventory owns the typed, versioned controller inventory use case.
// It validates one complete secret-free planner fleet before atomically
// replacing the durable desired resource set.
package inventory

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/controllerstore"
	"github.com/r314tive/pgdrill/internal/jsonutil"
	"github.com/r314tive/pgdrill/internal/planner"
)

const (
	kindFleetConfig    = "fleet-config"
	kindBackupSource   = "backup-source"
	kindTargetPool     = "target-pool"
	kindRestoreTarget  = "restore-target"
	kindProbeProfile   = "probe-profile"
	kindRecoveryPolicy = "recovery-policy"
	kindDrillSet       = "drill-set"
	fleetConfigID      = "default"
	pendingRevision    = "pending"
)

// Service validates and persists complete planner inventory generations.
type Service struct {
	store *controllerstore.Store
}

// Snapshot is the current typed fleet and its controller generation.
type Snapshot struct {
	Generation int64
	UpdatedAt  time.Time
	Configured bool
	Fleet      planner.Fleet
}

// ReplaceRequest applies one complete desired fleet with optimistic generation
// control. Resource revisions in Fleet must be empty; the service derives them
// from canonical content and immutable revision ancestry.
type ReplaceRequest struct {
	ExpectedGeneration int64
	ActorID            string
	Reason             string
	Fleet              planner.Fleet
}

type fleetConfig struct {
	SchemaVersion string `json:"schema_version"`
	MaxRuns       int    `json:"max_runs"`
}

// New returns a typed inventory service over one exclusively owned store.
func New(store *controllerstore.Store) (*Service, error) {
	if store == nil {
		return nil, fmt.Errorf("controller inventory store is required")
	}
	return &Service{store: store}, nil
}

// Current loads and validates the complete committed controller inventory.
func (s *Service) Current(ctx context.Context) (Snapshot, error) {
	if s == nil || s.store == nil {
		return Snapshot{}, fmt.Errorf("controller inventory service is not initialized")
	}
	raw, err := s.store.Inventory(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	return decodeSnapshot(raw)
}

// Replace validates the complete resulting planner fleet before one
// transactional generation replacement. It performs no scheduling or engine
// execution.
func (s *Service) Replace(ctx context.Context, request ReplaceRequest) (Snapshot, error) {
	if s == nil || s.store == nil {
		return Snapshot{}, fmt.Errorf("controller inventory service is not initialized")
	}
	current, err := s.store.Inventory(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	if current.Generation != request.ExpectedGeneration {
		return Snapshot{}, fmt.Errorf(
			"%w: expected %d, current %d",
			controllerstore.ErrInventoryConflict,
			request.ExpectedGeneration,
			current.Generation,
		)
	}
	if _, err := decodeSnapshot(current); err != nil {
		return Snapshot{}, fmt.Errorf("validate current controller inventory: %w", err)
	}
	desired, _, err := prepareFleet(request.Fleet, current)
	if err != nil {
		return Snapshot{}, fmt.Errorf("validate controller inventory: %w", err)
	}
	committed, err := s.store.ReplaceInventory(
		ctx,
		request.ExpectedGeneration,
		request.ActorID,
		request.Reason,
		desired,
	)
	if err != nil {
		return Snapshot{}, err
	}
	return decodeSnapshot(committed)
}

func prepareFleet(
	fleet planner.Fleet,
	current controllerstore.InventorySnapshot,
) ([]controllerstore.InventoryResourceInput, planner.Fleet, error) {
	fleet, err := cloneFleet(fleet)
	if err != nil {
		return nil, planner.Fleet{}, err
	}
	if err := requireUnassignedRevisions(fleet); err != nil {
		return nil, planner.Fleet{}, err
	}
	assignPendingRevisions(&fleet)
	normalized, err := planner.NormalizeAndValidate(fleet)
	if err != nil {
		return nil, planner.Fleet{}, err
	}

	for poolIndex := range normalized.TargetPools {
		pool := &normalized.TargetPools[poolIndex]
		for targetIndex := range pool.Targets {
			target := &pool.Targets[targetIndex]
			payload, err := encodeWithoutRevision(*target)
			if err != nil {
				return nil, planner.Fleet{}, fmt.Errorf(
					"encode target pool %q target %q: %w",
					pool.ID,
					target.ID,
					err,
				)
			}
			_, revision, err := controllerstore.PrepareInventoryResource(
				kindRestoreTarget,
				pool.ID+"/"+target.ID,
				"",
				payload,
			)
			if err != nil {
				return nil, planner.Fleet{}, err
			}
			target.Revision = revision
		}
	}

	currentByKey := make(map[string]controllerstore.InventoryHead, len(current.Heads))
	for _, head := range current.Heads {
		currentByKey[resourceKey(head.Kind, head.ID)] = head
	}
	desired := make([]controllerstore.InventoryResourceInput, 0,
		1+len(normalized.Sources)+len(normalized.TargetPools)+
			len(normalized.ProbeProfiles)+len(normalized.RecoveryPolicies)+len(normalized.DrillSets))

	configPayload, err := json.Marshal(fleetConfig{
		SchemaVersion: normalized.SchemaVersion,
		MaxRuns:       normalized.MaxRuns,
	})
	if err != nil {
		return nil, planner.Fleet{}, err
	}
	configInput, _, err := prepareTopLevelResource(
		kindFleetConfig,
		fleetConfigID,
		configPayload,
		currentByKey,
	)
	if err != nil {
		return nil, planner.Fleet{}, err
	}
	desired = append(desired, configInput)

	for index := range normalized.Sources {
		resource := &normalized.Sources[index]
		input, revision, err := prepareTypedResource(kindBackupSource, resource.ID, *resource, currentByKey)
		if err != nil {
			return nil, planner.Fleet{}, err
		}
		resource.Revision = revision
		desired = append(desired, input)
	}
	for index := range normalized.TargetPools {
		resource := &normalized.TargetPools[index]
		input, revision, err := prepareTypedResource(kindTargetPool, resource.ID, *resource, currentByKey)
		if err != nil {
			return nil, planner.Fleet{}, err
		}
		resource.Revision = revision
		desired = append(desired, input)
	}
	for index := range normalized.ProbeProfiles {
		resource := &normalized.ProbeProfiles[index]
		input, revision, err := prepareTypedResource(kindProbeProfile, resource.ID, *resource, currentByKey)
		if err != nil {
			return nil, planner.Fleet{}, err
		}
		resource.Revision = revision
		desired = append(desired, input)
	}
	for index := range normalized.RecoveryPolicies {
		resource := &normalized.RecoveryPolicies[index]
		input, revision, err := prepareTypedResource(kindRecoveryPolicy, resource.ID, *resource, currentByKey)
		if err != nil {
			return nil, planner.Fleet{}, err
		}
		resource.Revision = revision
		desired = append(desired, input)
	}
	for index := range normalized.DrillSets {
		resource := &normalized.DrillSets[index]
		input, revision, err := prepareTypedResource(kindDrillSet, resource.ID, *resource, currentByKey)
		if err != nil {
			return nil, planner.Fleet{}, err
		}
		resource.Revision = revision
		desired = append(desired, input)
	}
	encodedFleet, err := json.Marshal(normalized)
	if err != nil {
		return nil, planner.Fleet{}, fmt.Errorf("encode normalized controller inventory: %w", err)
	}
	if len(encodedFleet) > planner.MaxFleetBytes {
		return nil, planner.Fleet{}, fmt.Errorf(
			"normalized controller inventory exceeds %d bytes",
			planner.MaxFleetBytes,
		)
	}
	if _, err := planner.Build(normalized); err != nil {
		return nil, planner.Fleet{}, err
	}
	return desired, normalized, nil
}

func cloneFleet(fleet planner.Fleet) (planner.Fleet, error) {
	payload, err := json.Marshal(fleet)
	if err != nil {
		return planner.Fleet{}, fmt.Errorf("encode controller inventory input: %w", err)
	}
	if len(payload) > planner.MaxFleetBytes {
		return planner.Fleet{}, fmt.Errorf("controller inventory input exceeds %d bytes", planner.MaxFleetBytes)
	}
	var cloned planner.Fleet
	if err := jsonutil.DecodeOneStrict(payload, &cloned); err != nil {
		return planner.Fleet{}, fmt.Errorf("clone controller inventory input: %w", err)
	}
	return cloned, nil
}

func prepareTypedResource(
	kind string,
	id string,
	resource any,
	current map[string]controllerstore.InventoryHead,
) (controllerstore.InventoryResourceInput, string, error) {
	payload, err := encodeWithoutRevision(resource)
	if err != nil {
		return controllerstore.InventoryResourceInput{}, "", fmt.Errorf("encode %s %q: %w", kind, id, err)
	}
	return prepareTopLevelResource(kind, id, payload, current)
}

func prepareTopLevelResource(
	kind string,
	id string,
	payload json.RawMessage,
	current map[string]controllerstore.InventoryHead,
) (controllerstore.InventoryResourceInput, string, error) {
	head, exists := current[resourceKey(kind, id)]
	prior := ""
	if exists {
		prior = head.Revision
	}
	input, proposedRevision, err := controllerstore.PrepareInventoryResource(kind, id, prior, payload)
	if err != nil {
		return controllerstore.InventoryResourceInput{}, "", err
	}
	if exists && !head.Deleted && bytes.Equal(head.Payload, input.Payload) {
		return input, head.Revision, nil
	}
	return input, proposedRevision, nil
}

func decodeSnapshot(raw controllerstore.InventorySnapshot) (Snapshot, error) {
	result := Snapshot{Generation: raw.Generation, UpdatedAt: raw.UpdatedAt}
	active := 0
	configSeen := false
	for _, head := range raw.Heads {
		if !knownKind(head.Kind) {
			return Snapshot{}, fmt.Errorf("unsupported controller inventory kind %q", head.Kind)
		}
		if head.Deleted {
			continue
		}
		active++
		switch head.Kind {
		case kindFleetConfig:
			if head.ID != fleetConfigID || configSeen {
				return Snapshot{}, fmt.Errorf("invalid fleet configuration identity")
			}
			var config fleetConfig
			if err := jsonutil.DecodeOneStrict(head.Payload, &config); err != nil {
				return Snapshot{}, fmt.Errorf("decode fleet configuration: %w", err)
			}
			result.Fleet.SchemaVersion = config.SchemaVersion
			result.Fleet.MaxRuns = config.MaxRuns
			configSeen = true
		case kindBackupSource:
			var resource planner.BackupSource
			if err := decodeResource(head, &resource); err != nil {
				return Snapshot{}, err
			}
			resource.Revision = head.Revision
			result.Fleet.Sources = append(result.Fleet.Sources, resource)
		case kindTargetPool:
			var resource planner.TargetPool
			if err := decodeResource(head, &resource); err != nil {
				return Snapshot{}, err
			}
			resource.Revision = head.Revision
			result.Fleet.TargetPools = append(result.Fleet.TargetPools, resource)
		case kindProbeProfile:
			var resource planner.ProbeProfile
			if err := decodeResource(head, &resource); err != nil {
				return Snapshot{}, err
			}
			resource.Revision = head.Revision
			result.Fleet.ProbeProfiles = append(result.Fleet.ProbeProfiles, resource)
		case kindRecoveryPolicy:
			var resource planner.RecoveryPolicy
			if err := decodeResource(head, &resource); err != nil {
				return Snapshot{}, err
			}
			resource.Revision = head.Revision
			result.Fleet.RecoveryPolicies = append(result.Fleet.RecoveryPolicies, resource)
		case kindDrillSet:
			var resource planner.DrillSet
			if err := decodeResource(head, &resource); err != nil {
				return Snapshot{}, err
			}
			resource.Revision = head.Revision
			result.Fleet.DrillSets = append(result.Fleet.DrillSets, resource)
		}
	}
	if active == 0 && raw.Generation == 0 {
		return result, nil
	}
	if !configSeen || active < 2 {
		return Snapshot{}, fmt.Errorf("controller inventory generation %d is incomplete", raw.Generation)
	}
	normalized, err := planner.NormalizeAndValidate(result.Fleet)
	if err != nil {
		return Snapshot{}, fmt.Errorf("validate stored controller inventory: %w", err)
	}
	if _, err := planner.Build(normalized); err != nil {
		return Snapshot{}, fmt.Errorf("compile stored controller inventory: %w", err)
	}
	result.Fleet = normalized
	result.Configured = true
	return result, nil
}

func decodeResource(head controllerstore.InventoryHead, destination any) error {
	if err := jsonutil.DecodeOneStrict(head.Payload, destination); err != nil {
		return fmt.Errorf("decode %s %q: %w", head.Kind, head.ID, err)
	}
	return nil
}

func encodeWithoutRevision(resource any) (json.RawMessage, error) {
	payload, err := json.Marshal(resource)
	if err != nil {
		return nil, err
	}
	var object map[string]any
	if err := jsonutil.DecodeOne(payload, &object); err != nil {
		return nil, err
	}
	delete(object, "revision")
	return json.Marshal(object)
}

func requireUnassignedRevisions(fleet planner.Fleet) error {
	for _, source := range fleet.Sources {
		if source.Revision != "" {
			return fmt.Errorf("backup source %q revision must be empty", source.ID)
		}
	}
	for _, pool := range fleet.TargetPools {
		if pool.Revision != "" {
			return fmt.Errorf("target pool %q revision must be empty", pool.ID)
		}
		for _, target := range pool.Targets {
			if target.Revision != "" {
				return fmt.Errorf("target pool %q target %q revision must be empty", pool.ID, target.ID)
			}
		}
	}
	for _, profile := range fleet.ProbeProfiles {
		if profile.Revision != "" {
			return fmt.Errorf("probe profile %q revision must be empty", profile.ID)
		}
	}
	for _, policy := range fleet.RecoveryPolicies {
		if policy.Revision != "" {
			return fmt.Errorf("recovery policy %q revision must be empty", policy.ID)
		}
	}
	for _, set := range fleet.DrillSets {
		if set.Revision != "" {
			return fmt.Errorf("drill set %q revision must be empty", set.ID)
		}
	}
	return nil
}

func assignPendingRevisions(fleet *planner.Fleet) {
	for index := range fleet.Sources {
		fleet.Sources[index].Revision = pendingRevision
	}
	for poolIndex := range fleet.TargetPools {
		fleet.TargetPools[poolIndex].Revision = pendingRevision
		for targetIndex := range fleet.TargetPools[poolIndex].Targets {
			fleet.TargetPools[poolIndex].Targets[targetIndex].Revision = pendingRevision
		}
	}
	for index := range fleet.ProbeProfiles {
		fleet.ProbeProfiles[index].Revision = pendingRevision
	}
	for index := range fleet.RecoveryPolicies {
		fleet.RecoveryPolicies[index].Revision = pendingRevision
	}
	for index := range fleet.DrillSets {
		fleet.DrillSets[index].Revision = pendingRevision
	}
}

func knownKind(kind string) bool {
	switch kind {
	case kindFleetConfig,
		kindBackupSource,
		kindTargetPool,
		kindProbeProfile,
		kindRecoveryPolicy,
		kindDrillSet:
		return true
	default:
		return false
	}
}

func resourceKey(kind, id string) string {
	return strings.Join([]string{kind, id}, "\x00")
}
