package core

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/r314tive/pgdrill/internal/model"
)

func clockOrNow(clock func() time.Time) func() time.Time {
	if clock != nil {
		return clock
	}
	return func() time.Time { return time.Now().UTC() }
}

func orderedWallClock(clock func() time.Time) func() time.Time {
	var mutex sync.Mutex
	var last time.Time
	return func() time.Time {
		now := clock().UTC()
		mutex.Lock()
		defer mutex.Unlock()
		if now.Before(last) {
			return last
		}
		last = now
		return now
	}
}

func initialDrillResult(
	pgdrillVersion string,
	id string,
	specDigest string,
	spec model.DrillSpec,
	provider model.ProviderType,
	backup model.Backup,
	startedAt time.Time,
) model.DrillResult {
	var persistedSpec *model.DrillSpec
	if specDigest != "" {
		copy := spec
		persistedSpec = &copy
	}
	result := model.DrillResult{
		SchemaVersion:  model.CurrentReportSchemaVersion,
		PGDrillVersion: pgdrillVersion,
		ID:             drillID(id, startedAt),
		SpecDigest:     specDigest,
		Spec:           persistedSpec,
		Cluster:        spec.Cluster,
		Provider:       provider,
		Backup:         backup,
		Target:         spec.Target.Spec,
		RecoveryTarget: spec.RecoveryTarget,
		StartedAt:      startedAt,
		Status:         model.DrillStatusUnknown,
	}
	if pgdrillVersion != "" {
		result.Evidence = []model.EvidenceRecord{{
			ID:          "pgdrill:build-identity",
			Kind:        model.EvidenceRuntime,
			Source:      "pgdrill",
			CollectedAt: startedAt,
			Attributes: map[string]string{
				model.ProofSchemaAttribute: model.CurrentAssuranceProofSchema,
				model.ProofRoleAttribute:   model.ProofRoleBuildIdentity,
				"operation":                "build-identity",
				"version":                  pgdrillVersion,
			},
		}}
	}
	return result
}

func attemptContext(result model.DrillResult, spec model.DrillSpec) model.AttemptContext {
	return model.AttemptContext{
		Identity: model.AttemptIdentity{
			RunID:      result.ID,
			AttemptID:  result.AttemptID,
			SpecDigest: result.SpecDigest,
		},
		Target:         spec.Target.Spec,
		RecoveryTarget: spec.RecoveryTarget,
	}
}

func runPreflight(
	ctx context.Context,
	lifecycle *runLifecycle,
	preflight Preflight,
	result *model.DrillResult,
	name string,
) error {
	if preflight == nil {
		return nil
	}
	return lifecycle.RunStage(ctx, model.DrillStagePreflight, func() error {
		report, runErr := preflight.Check(ctx)
		report = report.Clone()
		var temporalErr error
		report, temporalErr = filterExternalCheckReportByTime(
			*result,
			report,
			lifecycle.clock().UTC(),
			name,
		)
		runErr = errors.Join(runErr, temporalErr)
		if result.Spec != nil && result.Spec.Mode == model.DrillModeNative && result.Provider.IsKnown() {
			report = bindProviderVersionProof(report, result.Provider)
		}
		outputErr := appendCheckReportOutput(result, report)
		if runErr != nil {
			runErr = errors.Join(runErr, outputErr)
			if reportErr := validateCheckReport(report, false); reportErr == nil {
				runErr = errors.Join(runErr, appendChecks(&result.Checks, report.Checks))
			} else {
				runErr = errors.Join(
					runErr,
					fmt.Errorf("invalid partial preflight report: %w", reportErr),
				)
			}
			return fmt.Errorf("run %s: %w", name, runErr)
		}
		if outputErr != nil {
			return fmt.Errorf("collect %s artifacts: %w", name, outputErr)
		}
		if err := validateCheckReport(report, true); err != nil {
			return fmt.Errorf("validate %s report: %w", name, err)
		}
		if err := appendChecks(&result.Checks, report.Checks); err != nil {
			return fmt.Errorf("collect %s checks: %w", name, err)
		}
		if hasFailedChecks(report.Checks) {
			return fmt.Errorf("%s failed", name)
		}
		if result.Spec != nil && result.Spec.Mode == model.DrillModeNative && result.Provider.IsKnown() {
			if err := requireNativeProviderVersionProof(*result, result.Provider); err != nil {
				return fmt.Errorf("prove %s provider version: %w", name, err)
			}
		}
		return nil
	})
}

func runPolicyEvaluation(
	ctx context.Context,
	lifecycle *runLifecycle,
	result *model.DrillResult,
	policy model.RecoveryPolicy,
	recoveryTarget model.RecoveryTarget,
	proofTime recoveryProofTime,
	clock func() time.Time,
) error {
	return lifecycle.RunStage(ctx, model.DrillStagePolicyEvaluation, func() error {
		if err := recordRecoveryPolicyEvaluation(result, policy, recoveryTarget, proofTime, clock); err != nil {
			return fmt.Errorf("evaluate recovery policy: %w", err)
		}
		return enforceRecoveryPolicy(result)
	})
}
