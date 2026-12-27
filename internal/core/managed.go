package core

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/finalize"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
	"github.com/r314tive/pgdrill/internal/runspec"
	"github.com/r314tive/pgdrill/internal/version"
)

type ManagedResolution struct {
	Backup           model.Backup
	Target           ManagedRestoreTarget
	RecoveryTarget   model.RecoveryTarget
	RecoveryVerifier RecoveryTargetVerifier
	Checks           PostRestoreChecker
	Probes           []model.ProbeDescriptor
}

type ManagedDrillRequest struct {
	ID        string
	AttemptID string
	Spec      runspec.Spec
	// Backup is a provisional identity used in reports before Resolve returns
	// the authoritative available backup.
	Backup model.Backup
	Start  DrillStart
}

type ManagedEngine struct {
	Resolver       ManagedDrillResolver
	Preflight      Preflight
	Sink           EvidenceSink
	EventSink      EventSink
	Checkpoints    Journal
	PGDrillVersion string
	Clock          func() time.Time

	FinalizationTimeout time.Duration
}

func (e ManagedEngine) Run(ctx context.Context, req ManagedDrillRequest) (model.DrillResult, error) {
	if err := validateExecutableSpec(req.Spec); err != nil {
		return model.DrillResult{}, fmt.Errorf("validate executable drill spec: %w", err)
	}
	if err := version.ValidateBuildIdentity(e.PGDrillVersion); err != nil {
		return model.DrillResult{}, fmt.Errorf("validate pgdrill build identity: %w", err)
	}
	clock := orderedWallClock(clockOrNow(e.Clock))
	start := req.Start
	startedAt := start.UTC()
	if startedAt.IsZero() {
		start = CaptureStart(clock)
		startedAt = start.UTC()
	} else if now := clock().UTC(); startedAt.After(now) {
		return model.DrillResult{}, fmt.Errorf(
			"managed drill started_at %s is later than current time %s",
			startedAt.Format(time.RFC3339Nano),
			now.Format(time.RFC3339Nano),
		)
	}
	specDocument := req.Spec.Document()
	recoveryTarget := specDocument.RecoveryTarget
	provisionalBackup := req.Backup.Clone()
	initialBackup := provisionalBackup
	initialBackupErr := validateProvisionalManagedBackup(provisionalBackup)
	var initialBackupProviderErr error
	if initialBackupErr == nil && specDocument.Source.Provider != "" &&
		provisionalBackup.ID != "" && provisionalBackup.Provider != specDocument.Source.Provider {
		initialBackupProviderErr = fmt.Errorf(
			"provisional managed backup provider %q does not match drill spec source provider %q",
			provisionalBackup.Provider,
			specDocument.Source.Provider,
		)
	}
	if initialBackupErr != nil {
		initialBackup = model.Backup{}
	}
	if initialBackupProviderErr != nil {
		initialBackup = model.Backup{}
	}
	reportedProvider := initialBackup.Provider
	if specDocument.Source.Provider != "" {
		reportedProvider = specDocument.Source.Provider
	}
	result := initialDrillResult(
		e.PGDrillVersion,
		req.ID,
		req.Spec.Digest(),
		specDocument,
		reportedProvider,
		initialBackup,
		startedAt,
	)

	lifecycle, err := newRunLifecycle(
		&result,
		req.AttemptID,
		e.Sink,
		e.EventSink,
		clock,
		e.FinalizationTimeout,
	)
	if err != nil {
		return result, fmt.Errorf("create managed drill lifecycle: %w", err)
	}
	attempt := attemptContext(result, specDocument)
	if e.Checkpoints != nil {
		release, claimErr := lifecycle.claim(ctx, e.Checkpoints, attempt.Identity, model.DrillModeManaged)
		if claimErr != nil {
			return model.DrillResult{}, claimErr
		}
		defer release()
	}
	if err := lifecycle.Start(ctx); err != nil {
		if policyErr := recordRecoveryPolicyEvaluation(&result, specDocument.Policy, recoveryTarget, recoveryProofTime{}, clock); policyErr != nil {
			err = errors.Join(err, fmt.Errorf("evaluate recovery policy: %w", policyErr))
		}
		result.Failure = model.NewDrillFailure(model.DrillStageReportWrite, err, result.Evidence)
		status := model.DrillStatusFailed
		if contextTerminated(ctx) {
			status = model.DrillStatusAborted
		}
		return lifecycle.FinishValidated(ctx, status, err, report.ValidateProduced)
	}

	var proofTime recoveryProofTime
	fail := func(stage model.DrillStage, runErr error) (model.DrillResult, error) {
		if result.PolicyEvaluation == nil {
			policyErr := recordRecoveryPolicyEvaluation(&result, specDocument.Policy, recoveryTarget, proofTime, clock)
			if policyErr != nil {
				runErr = errors.Join(runErr, fmt.Errorf("evaluate recovery policy: %w", policyErr))
			}
		}
		result.Failure = model.NewDrillFailure(stage, runErr, result.Evidence)
		status := model.DrillStatusFailed
		if contextTerminated(ctx) {
			status = model.DrillStatusAborted
		}
		return lifecycle.FinishValidated(ctx, status, runErr, report.ValidateProduced)
	}
	var operations *operationExecutor

	err = lifecycle.RunStage(ctx, model.DrillStageRequestValidation, func() error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("start managed drill: %w", err)
		}
		if e.Resolver == nil {
			return fmt.Errorf("managed drill resolver is required")
		}
		if specDocument.Mode != model.DrillModeManaged {
			return fmt.Errorf("managed engine requires drill mode %q, got %q", model.DrillModeManaged, specDocument.Mode)
		}
		if initialBackupErr != nil {
			return fmt.Errorf("validate provisional managed backup: %w", initialBackupErr)
		}
		if initialBackupProviderErr != nil {
			return initialBackupProviderErr
		}
		if err := validateManagedBackupSelection(specDocument.BackupSelection, provisionalBackup, true); err != nil {
			return fmt.Errorf("validate provisional managed backup selection: %w", err)
		}
		if e.Checkpoints == nil {
			return fmt.Errorf("checkpoint store is required")
		}
		if err := attempt.Validate(); err != nil {
			return fmt.Errorf("validate attempt context: %w", err)
		}
		var err error
		operations, err = newOperationExecutor(e.Checkpoints, &result, clock, e.FinalizationTimeout)
		if err != nil {
			return fmt.Errorf("create operation executor: %w", err)
		}
		return nil
	})
	if err != nil {
		return fail(model.DrillStageRequestValidation, err)
	}

	if err := runPreflight(ctx, lifecycle, e.Preflight, &result, "managed target preflight"); err != nil {
		return fail(model.DrillStagePreflight, err)
	}

	var resolution ManagedResolution
	err = lifecycle.RunStage(ctx, model.DrillStageTargetDiscovery, func() error {
		var discoveryReport model.CheckReport
		var resolveErr error
		resolution, discoveryReport, resolveErr = e.Resolver.Resolve(ctx, attempt.Clone())
		discoveryReport = discoveryReport.Clone()
		resolution.Backup = resolution.Backup.Clone()
		resolution.RecoveryTarget = resolution.RecoveryTarget.Clone()
		resolution.Probes = slices.Clone(resolution.Probes)
		var temporalErr error
		discoveryReport, temporalErr = filterExternalCheckReportByTime(
			result,
			discoveryReport,
			clock().UTC(),
			"managed target discovery",
		)
		resolveErr = errors.Join(resolveErr, temporalErr)
		artifactErr := appendCheckReportOutput(&result, discoveryReport)
		if resolveErr != nil {
			resolveErr = errors.Join(resolveErr, artifactErr)
			if reportErr := validateCheckReport(discoveryReport, false); reportErr == nil {
				resolveErr = errors.Join(resolveErr, appendChecks(&result.Checks, discoveryReport.Checks))
			} else {
				resolveErr = errors.Join(resolveErr, fmt.Errorf("invalid partial managed discovery report: %w", reportErr))
			}
			return fmt.Errorf("resolve managed restore target: %w", resolveErr)
		}
		if artifactErr != nil {
			return fmt.Errorf("collect managed discovery artifacts: %w", artifactErr)
		}
		if err := validateCheckReport(discoveryReport, false); err != nil {
			return fmt.Errorf("validate managed discovery report: %w", err)
		}
		if err := appendChecks(&result.Checks, discoveryReport.Checks); err != nil {
			return fmt.Errorf("collect managed discovery checks: %w", err)
		}
		if hasFailedChecks(discoveryReport.Checks) {
			return fmt.Errorf("managed target discovery failed")
		}
		if err := validateManagedResolution(
			specDocument.Source.Provider,
			specDocument.Target.Spec,
			recoveryTarget,
			specDocument.ProbeProfile.Probes,
			resolution,
		); err != nil {
			return fmt.Errorf("validate managed target resolution: %w", err)
		}
		if err := validateManagedBackupSelection(specDocument.BackupSelection, resolution.Backup, false); err != nil {
			return fmt.Errorf("validate resolved managed backup selection: %w", err)
		}
		if err := resolution.Target.BindAttempt(attempt.Clone()); err != nil {
			return fmt.Errorf("bind managed restore target attempt: %w", err)
		}
		result.Provider = resolution.Backup.Provider
		result.Backup = resolution.Backup.Clone()
		return nil
	})
	if err != nil {
		return fail(model.DrillStageTargetDiscovery, err)
	}
	if err := requireCheckCapacity(
		len(result.Checks),
		len(specDocument.ProbeProfile.Probes)+2,
		"managed start, recovery proof, and probe profile",
	); err != nil {
		return fail(model.DrillStageTargetDiscovery, err)
	}
	if err := requireEvidenceCapacity(
		len(result.Evidence),
		len(specDocument.ProbeProfile.Probes)+1,
		"managed recovery proof and probe profile",
	); err != nil {
		return fail(model.DrillStageTargetDiscovery, err)
	}

	cleanupOperation, err := model.NewOperation(attempt.Identity, model.DrillStageTargetCleanup, model.OperationTargetCleanup, "cleanup-target", 1)
	if err != nil {
		return fail(model.DrillStageTargetDiscovery, fmt.Errorf("create managed target cleanup operation: %w", err))
	}
	cleanup := func() error {
		if operations.cleanupOwner != cleanupOperation.Identity {
			return nil
		}
		return lifecycle.RunFinalizationStage(ctx, model.DrillStageTargetCleanup, func() error {
			cleanupCtx, cancel := finalize.Context(ctx, e.FinalizationTimeout)
			output, destroyErr := operations.Execute(cleanupCtx, resolution.Target, cleanupOperation, true, func() (operationOutput, error) {
				evidence, err := resolution.Target.Destroy(cleanupCtx)
				return operationOutput{evidence: evidence}, err
			})
			cancel()
			var temporalErr error
			output, temporalErr = filterExternalOperationOutputByTime(
				result,
				output,
				clock().UTC(),
				"managed target cleanup",
			)
			outputErr := appendOperationOutput(&result, output)
			cleanupErr := errors.Join(outputErr, temporalErr)
			if destroyErr != nil {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("destroy managed restore target: %w", destroyErr))
			}
			if err := ctx.Err(); err != nil {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("managed drill canceled during target cleanup: %w", err))
			}
			return cleanupErr
		})
	}

	var pg model.RunningPostgres
	err = lifecycle.RunStage(ctx, model.DrillStageTargetStart, func() error {
		operation, operationErr := model.NewOperation(attempt.Identity, model.DrillStageTargetStart, model.OperationManagedStart, "start-managed-target", 0)
		if operationErr != nil {
			return fmt.Errorf("create managed target start operation: %w", operationErr)
		}
		output, startErr := operations.Execute(ctx, resolution.Target, operation, false, func() (operationOutput, error) {
			running, report, err := resolution.Target.Start(ctx)
			return operationOutput{postgres: &running, report: report}, err
		})
		var temporalErr error
		output, temporalErr = filterExternalOperationOutputByTime(
			result,
			output,
			clock().UTC(),
			"managed target start",
		)
		startErr = errors.Join(startErr, temporalErr)
		startReport := output.report
		evidenceErr := appendStandaloneEvidence(&result.Evidence, output.evidence)
		artifactErr := appendCheckReportOutput(&result, startReport)
		if startErr != nil {
			startErr = errors.Join(startErr, evidenceErr, artifactErr)
			if reportErr := validateCheckReport(startReport, false); reportErr == nil {
				startErr = errors.Join(startErr, appendChecks(&result.Checks, startReport.Checks))
			} else {
				startErr = errors.Join(startErr, fmt.Errorf("invalid partial managed target start report: %w", reportErr))
			}
			return fmt.Errorf("start managed restore target: %w", startErr)
		}
		if evidenceErr != nil {
			return fmt.Errorf("collect managed target start evidence: %w", evidenceErr)
		}
		if artifactErr != nil {
			return fmt.Errorf("collect managed target artifacts: %w", artifactErr)
		}
		if output.postgres == nil {
			return fmt.Errorf("managed target start operation returned no running postgres")
		}
		pg = *output.postgres
		if err := validateCheckReport(startReport, true); err != nil {
			return fmt.Errorf("validate managed target start report: %w", err)
		}
		if err := appendChecks(&result.Checks, startReport.Checks); err != nil {
			return fmt.Errorf("collect managed target start checks: %w", err)
		}
		if hasFailedChecks(startReport.Checks) {
			return fmt.Errorf("managed restore target failed readiness checks")
		}
		return nil
	})
	if err != nil {
		cleanupErr := cleanup()
		return fail(model.DrillStageTargetStart, errors.Join(err, cleanupErr))
	}

	err = lifecycle.RunStage(ctx, model.DrillStageProbeExecution, func() error {
		proofReport, proofErr := runRecoveryTargetProof(
			ctx,
			resolution.RecoveryVerifier,
			pg,
			recoveryTarget,
		)
		var temporalErr error
		proofReport, temporalErr = filterExternalCheckReportByTime(
			result,
			proofReport,
			clock().UTC(),
			"managed recovery target proof",
		)
		proofErr = errors.Join(proofErr, temporalErr)
		if err := appendRecoveryTargetProof(&result, proofReport, proofErr); err != nil {
			return err
		}
		checkReport, checkErr := resolution.Checks.Check(ctx, pg)
		checkReport = checkReport.Clone()
		checkReport, temporalErr = filterExternalCheckReportByTime(
			result,
			checkReport,
			clock().UTC(),
			"managed post-restore checks",
		)
		checkErr = errors.Join(checkErr, temporalErr)
		boundChecks, bindingErr := bindResolvedProbeChecks(
			resolution.Probes,
			checkReport.Checks,
			checkErr == nil,
		)
		if bindingErr == nil {
			checkReport.Checks = boundChecks
			bindingErr = bindResolvedProbeEvidence(checkReport.Checks, checkReport.Evidence)
		}
		artifactErr := appendCheckReportOutput(&result, checkReport)
		if bindingErr != nil {
			return fmt.Errorf(
				"run post-restore checks: %w",
				errors.Join(checkErr, artifactErr, fmt.Errorf("bind post-restore checks: %w", bindingErr)),
			)
		}
		if checkErr != nil {
			checkErr = errors.Join(checkErr, artifactErr)
			if reportErr := validateCheckReport(checkReport, false); reportErr == nil {
				checkErr = errors.Join(checkErr, appendChecks(&result.Checks, checkReport.Checks))
			} else {
				checkErr = errors.Join(checkErr, fmt.Errorf("invalid partial post-restore check report: %w", reportErr))
			}
			return fmt.Errorf("run post-restore checks: %w", checkErr)
		}
		if artifactErr != nil {
			return fmt.Errorf("collect post-restore check artifacts: %w", artifactErr)
		}
		if err := validateCheckReport(checkReport, true); err != nil {
			return fmt.Errorf("validate post-restore check report: %w", err)
		}
		if err := validateProbeEvidenceProof(result.Target.Type, resolution.Probes, checkReport.Checks, checkReport.Evidence); err != nil {
			return fmt.Errorf("validate post-restore probe evidence: %w", err)
		}
		if err := appendChecks(&result.Checks, checkReport.Checks); err != nil {
			return fmt.Errorf("collect post-restore checks: %w", err)
		}
		if hasFailedChecks(checkReport.Checks) {
			return fmt.Errorf("post-restore checks failed")
		}
		proofTime = start.proof(clock)
		return nil
	})
	if err != nil {
		cleanupErr := cleanup()
		return fail(model.DrillStageProbeExecution, errors.Join(err, cleanupErr))
	}

	if err := cleanup(); err != nil {
		return fail(model.DrillStageTargetCleanup, err)
	}
	err = runPolicyEvaluation(
		ctx,
		lifecycle,
		&result,
		specDocument.Policy,
		recoveryTarget,
		proofTime,
		clock,
	)
	if err != nil {
		return fail(model.DrillStagePolicyEvaluation, err)
	}
	return lifecycle.FinishValidated(ctx, model.DrillStatusPassed, nil, report.ValidateProduced)
}

func validateManagedResolution(
	requestedProvider model.ProviderType,
	requestedTarget model.TargetSpec,
	requestedRecovery model.RecoveryTarget,
	expectedProbes []model.ProbeDescriptor,
	resolution ManagedResolution,
) error {
	if resolution.Target == nil {
		return fmt.Errorf("managed restore target is required")
	}
	if resolution.Checks == nil {
		return fmt.Errorf("post-restore checker is required")
	}
	if resolution.Target.Type() != requestedTarget.Type {
		return fmt.Errorf("managed restore target type %q does not match requested target type %q", resolution.Target.Type(), requestedTarget.Type)
	}
	if err := validateProbeDescriptors(expectedProbes, resolution.Probes); err != nil {
		return err
	}
	backup := resolution.Backup
	if strings.TrimSpace(backup.ID) == "" {
		return fmt.Errorf("resolved backup id is required")
	}
	if backup.ID != strings.TrimSpace(backup.ID) {
		return fmt.Errorf("resolved backup id must not contain surrounding whitespace")
	}
	if strings.TrimSpace(backup.ProviderID) == "" {
		return fmt.Errorf("resolved backup provider_id is required")
	}
	if backup.ProviderID != strings.TrimSpace(backup.ProviderID) {
		return fmt.Errorf("resolved backup provider_id must not contain surrounding whitespace")
	}
	if backup.Provider != "" && !backup.Provider.IsKnown() {
		return fmt.Errorf("resolved backup provider %q is unsupported", backup.Provider)
	}
	if requestedProvider != "" && backup.Provider != requestedProvider {
		return fmt.Errorf(
			"resolved managed backup provider %q does not match drill spec source provider %q",
			backup.Provider,
			requestedProvider,
		)
	}
	if backup.Provider != "" && backup.ID != model.ProviderScopedID(backup.Provider, backup.ProviderID) {
		return fmt.Errorf("resolved backup id %q does not match provider-scoped id", backup.ID)
	}
	if !backup.Kind.IsKnown() {
		return fmt.Errorf("resolved backup kind %q is unsupported", backup.Kind)
	}
	if backup.Status != model.BackupStatusAvailable {
		return fmt.Errorf("resolved backup %q is not available", backup.ID)
	}
	if err := backup.ValidateRecoveryMetadata(); err != nil {
		return fmt.Errorf("resolved backup %q has invalid recovery metadata: %w", backup.ID, err)
	}
	if !resolution.RecoveryTarget.Type.IsKnown() {
		return fmt.Errorf("resolved recovery target is required")
	}
	if err := resolution.RecoveryTarget.Validate(); err != nil {
		return fmt.Errorf("resolved recovery target is invalid: %w", err)
	}
	if !reflect.DeepEqual(resolution.RecoveryTarget.Normalized(), requestedRecovery.Normalized()) {
		return fmt.Errorf("resolved recovery target %#v does not match requested target %#v", resolution.RecoveryTarget, requestedRecovery)
	}
	if resolution.RecoveryVerifier == nil {
		return fmt.Errorf("recovery target verifier is required")
	}
	return nil
}

func validateManagedBackupSelection(selection model.BackupSelection, backup model.Backup, allowEmpty bool) error {
	if backup.ID == "" {
		if allowEmpty && selection.Type == model.BackupSelectionLatestAvailable {
			return nil
		}
		return fmt.Errorf("managed backup selection requires a resolved backup")
	}
	if selection.Type == model.BackupSelectionByID && backup.ID != selection.BackupID {
		return fmt.Errorf("resolved backup %q does not match requested backup %q", backup.ID, selection.BackupID)
	}
	return nil
}

func validateProvisionalManagedBackup(backup model.Backup) error {
	if backup.ID == "" {
		if backup.Provider != "" || backup.ProviderID != "" {
			return fmt.Errorf("backup id is required when provider identity is present")
		}
		if backup.Kind != "" && !backup.Kind.IsKnown() {
			return fmt.Errorf("provisional backup kind %q is unsupported", backup.Kind)
		}
		if backup.Status != "" && !backup.Status.IsKnown() {
			return fmt.Errorf("provisional backup status %q is unsupported", backup.Status)
		}
		if err := backup.ValidateRecoveryMetadata(); err != nil {
			return fmt.Errorf("provisional backup has invalid recovery metadata: %w", err)
		}
		return nil
	}
	if backup.ID != strings.TrimSpace(backup.ID) {
		return fmt.Errorf("provisional backup id must not contain surrounding whitespace")
	}
	if strings.TrimSpace(backup.ProviderID) == "" {
		return fmt.Errorf("provisional backup provider_id is required")
	}
	if backup.ProviderID != strings.TrimSpace(backup.ProviderID) {
		return fmt.Errorf("provisional backup provider_id must not contain surrounding whitespace")
	}
	if !backup.Kind.IsKnown() {
		return fmt.Errorf("provisional backup kind %q is unsupported", backup.Kind)
	}
	if !backup.Status.IsKnown() {
		return fmt.Errorf("provisional backup status %q is unsupported", backup.Status)
	}
	if backup.Provider != "" {
		if !backup.Provider.IsKnown() {
			return fmt.Errorf("provisional backup provider %q is unsupported", backup.Provider)
		}
		if backup.ID != model.ProviderScopedID(backup.Provider, backup.ProviderID) {
			return fmt.Errorf("provisional backup id %q does not match provider-scoped id", backup.ID)
		}
	}
	if err := backup.ValidateRecoveryMetadata(); err != nil {
		return fmt.Errorf("provisional backup has invalid recovery metadata: %w", err)
	}
	return nil
}

type PostRestoreCheckerFunc func(context.Context, model.RunningPostgres) (model.CheckReport, error)

func (f PostRestoreCheckerFunc) Check(ctx context.Context, pg model.RunningPostgres) (model.CheckReport, error) {
	return f(ctx, pg)
}
