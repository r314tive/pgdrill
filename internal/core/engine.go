package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	catalogproof "github.com/r314tive/pgdrill/internal/evidence/catalog"
	"github.com/r314tive/pgdrill/internal/evidence/objectreads"
	"github.com/r314tive/pgdrill/internal/evidence/pitr"
	"github.com/r314tive/pgdrill/internal/finalize"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/recoveryproof"
	"github.com/r314tive/pgdrill/internal/report"
	"github.com/r314tive/pgdrill/internal/runspec"
	"github.com/r314tive/pgdrill/internal/version"
)

type DrillRequest struct {
	ID        string
	AttemptID string
	Spec      runspec.Spec
}

type ObjectObserver interface {
	InventoryDigest() string
	Seal(context.Context) ([]model.ObjectRead, error)
}

type Engine struct {
	ObjectObserver   ObjectObserver
	Source           BackupSource
	CatalogValidator BackupCatalogValidator
	Planner          RestorePlanner
	Target           RestoreTarget
	Preflight        Preflight
	Probes           []Probe
	Sink             EvidenceSink
	EventSink        EventSink
	Checkpoints      Journal
	PGDrillVersion   string
	Clock            func() time.Time

	FinalizationTimeout time.Duration
}

func (e Engine) Run(ctx context.Context, req DrillRequest) (model.DrillResult, error) {
	if e.Source == nil {
		return model.DrillResult{}, fmt.Errorf("backup source is required")
	}
	if e.CatalogValidator == nil {
		return model.DrillResult{}, fmt.Errorf("backup catalog validator is required")
	}
	if e.Planner == nil {
		return model.DrillResult{}, fmt.Errorf("restore planner is required")
	}
	if e.Target == nil {
		return model.DrillResult{}, fmt.Errorf("restore target is required")
	}
	if err := validateExecutableSpec(req.Spec); err != nil {
		return model.DrillResult{}, fmt.Errorf("validate executable drill spec: %w", err)
	}
	if err := version.ValidateBuildIdentity(e.PGDrillVersion); err != nil {
		return model.DrillResult{}, fmt.Errorf("validate pgdrill build identity: %w", err)
	}
	if e.Preflight == nil {
		return model.DrillResult{}, fmt.Errorf("native provider-version preflight is required")
	}

	e.Probes = slices.Clone(e.Probes)
	providerType := e.Source.Type()
	targetType := e.Target.Type()
	clock := orderedWallClock(clockOrNow(e.Clock))
	start := CaptureStart(clock)
	startedAt := start.UTC()
	specDocument := req.Spec.Document()
	recoveryTarget := specDocument.RecoveryTarget
	result := initialDrillResult(
		e.PGDrillVersion,
		req.ID,
		req.Spec.Digest(),
		specDocument,
		specDocument.Source.Provider,
		model.Backup{},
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
		return result, fmt.Errorf("create drill lifecycle: %w", err)
	}
	attempt := attemptContext(result, specDocument)
	ctx, releaseTarget, err := e.Target.AcquireTarget(ctx, attempt.Target)
	if err != nil {
		return model.DrillResult{}, fmt.Errorf("claim execution target: %w", err)
	}
	defer releaseTarget()
	if e.Checkpoints != nil {
		release, claimErr := lifecycle.claim(ctx, e.Checkpoints, attempt.Identity, model.DrillModeNative)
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
	var recoveryVerifier RecoveryTargetVerifier
	var archiveVerifier LaunchArchiveVerifier

	err = lifecycle.RunStage(ctx, model.DrillStageRequestValidation, func() error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("start drill: %w", err)
		}
		if !providerType.IsKnown() {
			return fmt.Errorf("backup provider type %q is unsupported", providerType)
		}
		if specDocument.Mode != model.DrillModeNative {
			return fmt.Errorf("native engine requires drill mode %q, got %q", model.DrillModeNative, specDocument.Mode)
		}
		if specDocument.Source.Provider != providerType {
			return fmt.Errorf("backup source provider %q does not match drill spec provider %q", providerType, specDocument.Source.Provider)
		}
		if !targetType.IsKnown() {
			return fmt.Errorf("restore target implementation type %q is unsupported", targetType)
		}
		if specDocument.Target.Spec.Type != targetType {
			return fmt.Errorf("restore target type %q does not match drill spec target type %q", targetType, specDocument.Target.Spec.Type)
		}
		var ok bool
		if pin := specDocument.Source.ObjectInventoryDigest; pin != "" {
			if e.ObjectObserver == nil || e.ObjectObserver.InventoryDigest() != pin {
				return fmt.Errorf("object inventory observer missing or mismatched")
			}
		} else if e.ObjectObserver != nil {
			return fmt.Errorf("unexpected object inventory observer")
		}
		if specDocument.Source.ArchiveContentDigest != "" || specDocument.Source.ObjectInventoryDigest != "" {
			archiveVerifier, ok = e.Target.(LaunchArchiveVerifier)
			if !ok {
				return fmt.Errorf("target cannot verify archive content before PostgreSQL launch")
			}
		}
		recoveryVerifier, ok = e.Target.(RecoveryTargetVerifier)
		if !ok || recoveryVerifier == nil {
			return fmt.Errorf("restore target does not implement recovery target verification")
		}
		if validator, ok := e.Target.(TargetValidator); ok {
			if err := validator.Validate(ctx, specDocument.Target.Spec.Clone()); err != nil {
				return fmt.Errorf("validate restore target: %w", err)
			}
		}
		if err := validateProbeBindings(specDocument.ProbeProfile.Probes, e.Probes); err != nil {
			return err
		}
		if e.Checkpoints == nil {
			return fmt.Errorf("checkpoint store is required")
		}
		if err := attempt.Validate(); err != nil {
			return fmt.Errorf("validate attempt context: %w", err)
		}
		if err := e.Target.BindAttempt(attempt.Clone()); err != nil {
			return fmt.Errorf("bind restore target attempt: %w", err)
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

	if err := runPreflight(ctx, lifecycle, e.Preflight, &result, "preflight"); err != nil {
		return fail(model.DrillStagePreflight, err)
	}

	var catalog model.BackupCatalog
	err = lifecycle.RunStage(ctx, model.DrillStageBackupDiscovery, func() error {
		var discoverErr error
		catalog, discoverErr = e.Source.DiscoverBackups(ctx)
		catalog = catalog.Clone()
		var temporalErr error
		catalog.Evidence, temporalErr = filterExternalEvidenceByTime(
			result,
			catalog.Evidence,
			clock().UTC(),
			"backup discovery",
		)
		discoverErr = errors.Join(discoverErr, temporalErr)
		discoveryEvidence, proofErr := bindBackupDiscoveryProof(catalog.Evidence, providerType)
		evidenceErr := appendStandaloneEvidence(&result.Evidence, discoveryEvidence)
		if discoverErr != nil {
			return errors.Join(
				fmt.Errorf("discover backups: %w", discoverErr),
				evidenceErr,
				proofErr,
			)
		}
		if evidenceErr != nil {
			return fmt.Errorf("collect backup discovery evidence: %w", evidenceErr)
		}
		if proofErr != nil {
			return fmt.Errorf("prove backup discovery: %w", proofErr)
		}
		if err := validateBackupCatalog(providerType, catalog); err != nil {
			return fmt.Errorf("validate provider catalog: %w", err)
		}
		return nil
	})
	if err != nil {
		return fail(model.DrillStageBackupDiscovery, err)
	}

	var backup model.Backup
	err = lifecycle.RunStage(ctx, model.DrillStageBackupSelection, func() error {
		selected, selectErr := SelectBackup(specDocument.BackupSelection, catalog, recoveryTarget)
		if selectErr != nil {
			return fmt.Errorf("select backup: %w", selectErr)
		}
		var canonicalErr error
		backup, canonicalErr = canonicalSelectedBackup(catalog, selected)
		if canonicalErr != nil {
			return fmt.Errorf("validate selected backup: %w", canonicalErr)
		}
		result.Backup = backup.Clone()
		if providerType == model.ProviderWALG {
			return catalogproof.ValidateSelection(result)
		}
		return nil
	})
	if err != nil {
		return fail(model.DrillStageBackupSelection, err)
	}

	err = lifecycle.RunStage(ctx, model.DrillStageCatalogValidation, func() error {
		checkReport, validateErr := e.CatalogValidator.ValidateCatalog(ctx, catalog.Clone(), backup.Clone(), recoveryTarget.Clone())
		checkReport = checkReport.Clone()
		var temporalErr error
		checkReport, temporalErr = filterExternalCheckReportByTime(
			result,
			checkReport,
			clock().UTC(),
			"catalog validation",
		)
		validateErr = errors.Join(validateErr, temporalErr)
		var proofErr error
		if validateErr == nil {
			checkReport, proofErr = bindCatalogValidationProof(checkReport, providerType, backup)
			if providerType == model.ProviderWALG && proofErr == nil {
				proofErr = catalogproof.ValidateCommands(result, checkReport.Evidence)
			}
		}
		artifactErr := appendCheckReportOutput(&result, checkReport)
		if validateErr != nil {
			validateErr = errors.Join(validateErr, artifactErr)
			if reportErr := validateCheckReport(checkReport, false); reportErr == nil {
				validateErr = errors.Join(validateErr, appendChecks(&result.Checks, checkReport.Checks))
			} else {
				validateErr = errors.Join(validateErr, fmt.Errorf("invalid partial catalog check report: %w", reportErr))
			}
			return fmt.Errorf("validate catalog: %w", validateErr)
		}
		if artifactErr != nil {
			return fmt.Errorf("collect catalog validation artifacts: %w", artifactErr)
		}
		if err := validateCheckReport(checkReport, true); err != nil {
			return fmt.Errorf("validate catalog check report: %w", err)
		}
		if err := appendChecks(&result.Checks, checkReport.Checks); err != nil {
			return fmt.Errorf("collect catalog validation checks: %w", err)
		}
		if hasFailedChecks(checkReport.Checks) {
			return fmt.Errorf("catalog validation failed")
		}
		if proofErr != nil {
			return proofErr
		}
		return nil
	})
	if err != nil {
		return fail(model.DrillStageCatalogValidation, err)
	}
	if err := requireCheckCapacity(
		len(result.Checks),
		len(specDocument.ProbeProfile.Probes)+1,
		"native recovery proof and probe profile",
	); err != nil {
		return fail(model.DrillStageCatalogValidation, err)
	}
	if err := requireEvidenceCapacity(
		len(result.Evidence),
		len(specDocument.ProbeProfile.Probes)+1,
		"native recovery proof and probe profile",
	); err != nil {
		return fail(model.DrillStageCatalogValidation, err)
	}

	var plan model.RestorePlan
	err = lifecycle.RunStage(ctx, model.DrillStageRestorePlanning, func() error {
		var planErr error
		plan, planErr = e.Planner.PlanRestore(ctx, backup.Clone(), recoveryTarget.Clone(), specDocument.Target.Spec.Clone())
		plan = plan.Clone()
		var temporalErr error
		plan.Evidence, temporalErr = filterExternalEvidenceByTime(
			result,
			plan.Evidence,
			clock().UTC(),
			"restore plan",
		)
		planErr = errors.Join(planErr, temporalErr)
		evidenceErr := appendStandaloneEvidence(&result.Evidence, plan.Evidence)
		if planErr != nil {
			return errors.Join(
				fmt.Errorf("plan restore: %w", planErr),
				evidenceErr,
			)
		}
		if evidenceErr != nil {
			return fmt.Errorf("collect restore plan evidence: %w", evidenceErr)
		}
		if err := validateRestorePlan(providerType, backup, recoveryTarget, specDocument.Target.Spec, plan); err != nil {
			return fmt.Errorf("validate restore plan: %w", err)
		}
		if providerType == model.ProviderWALG {
			return catalogproof.ValidateArchivePlan(result, plan)
		}
		return nil
	})
	if err != nil {
		return fail(model.DrillStageRestorePlanning, err)
	}
	if err := requireEvidenceCapacity(
		len(result.Evidence),
		len(specDocument.ProbeProfile.Probes)+1,
		"native recovery proof and probe profile",
	); err != nil {
		return fail(model.DrillStageRestorePlanning, err)
	}

	prepared := false
	cleanupOperation, err := model.NewOperation(attempt.Identity, model.DrillStageTargetCleanup, model.OperationTargetCleanup, "cleanup-target", len(plan.Steps)+2)
	if err != nil {
		return fail(model.DrillStageRestorePlanning, fmt.Errorf("create target cleanup operation: %w", err))
	}
	cleanup := func() error {
		if !prepared {
			return nil
		}
		return lifecycle.RunFinalizationStage(ctx, model.DrillStageTargetCleanup, func() error {
			cleanupCtx, cancel := finalize.Context(ctx, e.FinalizationTimeout)
			output, destroyErr := operations.Execute(cleanupCtx, e.Target, cleanupOperation, true, func() (operationOutput, error) {
				evidence, err := e.Target.Destroy(cleanupCtx)
				return operationOutput{evidence: evidence}, err
			})
			cancel()
			var temporalErr error
			output, temporalErr = filterExternalOperationOutputByTime(
				result,
				output,
				clock().UTC(),
				"target cleanup",
			)
			outputErr := appendOperationOutput(&result, output)
			prepared = false
			cleanupErr := errors.Join(outputErr, temporalErr)
			if destroyErr != nil {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("destroy restore target: %w", destroyErr))
			}
			if err := ctx.Err(); err != nil {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("restore drill canceled during target cleanup: %w", err))
			}
			return cleanupErr
		})
	}

	err = lifecycle.RunStage(ctx, model.DrillStageTargetPreparation, func() error {
		operation, operationErr := model.NewOperation(attempt.Identity, model.DrillStageTargetPreparation, model.OperationTargetPrepare, "prepare-target", 0)
		if operationErr != nil {
			return fmt.Errorf("create target preparation operation: %w", operationErr)
		}
		output, prepareErr := operations.Execute(ctx, e.Target, operation, false, func() (operationOutput, error) {
			prepared = true
			return operationOutput{}, e.Target.Prepare(ctx, specDocument.Target.Spec.Clone())
		})
		var temporalErr error
		output, temporalErr = filterExternalOperationOutputByTime(
			result,
			output,
			clock().UTC(),
			"target preparation",
		)
		prepareErr = errors.Join(prepareErr, temporalErr)
		outputErr := appendOperationOutput(&result, output)
		if prepareErr != nil {
			return errors.Join(
				fmt.Errorf("prepare restore target: %w", prepareErr),
				outputErr,
			)
		}
		if outputErr != nil {
			return fmt.Errorf("collect target preparation output: %w", outputErr)
		}
		return nil
	})
	if err != nil {
		cleanupErr := cleanup()
		if cleanupErr != nil {
			return fail(model.DrillStageTargetPreparation, errors.Join(err, cleanupErr))
		}
		return fail(model.DrillStageTargetPreparation, err)
	}

	err = lifecycle.RunStage(ctx, model.DrillStageRestoreExecution, func() error {
		for index, step := range plan.Steps {
			fetch := catalogproof.IsFetchStep(backup, step)
			operation, operationErr := model.NewOperation(attempt.Identity, model.DrillStageRestoreExecution, model.OperationRestoreStep, step.Name, index+1)
			if operationErr != nil {
				return fmt.Errorf("create restore step %q operation: %w", step.Name, operationErr)
			}
			output, executeErr := operations.Execute(ctx, e.Target, operation, false, func() (operationOutput, error) {
				evidence, err := e.Target.Execute(ctx, step.Clone())
				return operationOutput{evidence: evidence}, err
			})
			var temporalErr error
			output, temporalErr = filterExternalOperationOutputByTime(
				result,
				output,
				clock().UTC(),
				"restore step "+step.Name,
			)
			executeErr = errors.Join(executeErr, temporalErr)
			output = bindOperationOutputProof(
				output,
				model.ProofRoleRestoreExecution,
				providerType,
				backup.ID,
				operation,
			)
			proofErr := requireOperationOutputProof(result, output, model.ProofRoleRestoreExecution, providerType, backup.ID, operation)
			if fetch && proofErr == nil {
				proofErr = catalogproof.ValidateFetchResult(backup, plan.Runtime.DataDirectory, output.evidence)
				if proofErr == nil {
					proofErr = catalogproof.ValidateCommands(result, output.evidence)
				}
			}
			outputErr := appendOperationOutput(&result, output)
			if executeErr != nil {
				return errors.Join(
					fmt.Errorf("execute restore step %q: %w", step.Name, executeErr),
					outputErr,
				)
			}
			if outputErr != nil {
				return fmt.Errorf("collect restore step %q output: %w", step.Name, outputErr)
			}
			if proofErr != nil {
				return fmt.Errorf("prove restore step %q: %w", step.Name, proofErr)
			}
		}
		return nil
	})
	if err != nil {
		cleanupErr := cleanup()
		return fail(model.DrillStageRestoreExecution, errors.Join(err, cleanupErr))
	}

	var pg model.RunningPostgres
	err = lifecycle.RunStage(ctx, model.DrillStagePostgresStart, func() error {
		if providerType == model.ProviderWALG {
			plan.Runtime.ArchiveDigest = specDocument.Source.ArchiveDigest
			plan.Runtime.ArchiveContentDigest = specDocument.Source.ArchiveContentDigest
			plan.Runtime.ObjectInventoryDigest = specDocument.Source.ObjectInventoryDigest
		}
		if archiveVerifier != nil {
			if err := archiveVerifier.VerifyLaunchArchive(ctx, plan.Runtime); err != nil {
				return err
			}
		}
		operation, operationErr := model.NewOperation(attempt.Identity, model.DrillStagePostgresStart, model.OperationPostgresStart, "start-postgres", len(plan.Steps)+1)
		if operationErr != nil {
			return fmt.Errorf("create postgres start operation: %w", operationErr)
		}
		output, startErr := operations.Execute(ctx, e.Target, operation, false, func() (operationOutput, error) {
			running, evidence, err := e.Target.StartPostgres(ctx, plan.Runtime)
			return operationOutput{postgres: &running, evidence: evidence}, err
		})
		var temporalErr error
		output, temporalErr = filterExternalOperationOutputByTime(
			result,
			output,
			clock().UTC(),
			"postgres start",
		)
		startErr = errors.Join(startErr, temporalErr)
		output = bindOperationOutputProof(
			output,
			model.ProofRolePostgresStart,
			providerType,
			backup.ID,
			operation,
		)
		proofErr := requireOperationOutputProof(result, output, model.ProofRolePostgresStart, providerType, backup.ID, operation)
		outputErr := appendOperationOutput(&result, output)
		if startErr != nil {
			return errors.Join(fmt.Errorf("start postgres: %w", startErr), outputErr)
		}
		if outputErr != nil {
			return fmt.Errorf("collect postgres start output: %w", outputErr)
		}
		if proofErr != nil {
			return fmt.Errorf("prove postgres start: %w", proofErr)
		}
		if output.postgres == nil {
			return fmt.Errorf("start postgres operation returned no running postgres")
		}
		pg = *output.postgres
		return nil
	})
	if err != nil {
		cleanupErr := cleanup()
		return fail(model.DrillStagePostgresStart, errors.Join(err, cleanupErr))
	}

	err = lifecycle.RunStage(ctx, model.DrillStageProbeExecution, func() error {
		pg.ObserveSystem = providerType == model.ProviderWALG
		proofReport, proofErr := runRecoveryTargetProof(
			ctx,
			recoveryVerifier,
			pg,
			recoveryTarget,
		)
		var temporalErr error
		proofReport, temporalErr = filterExternalCheckReportByTime(
			result,
			proofReport,
			clock().UTC(),
			"recovery target proof",
		)
		proofErr = errors.Join(proofErr, temporalErr)
		if err := appendRecoveryTargetProof(&result, proofReport, proofErr); err != nil {
			return err
		}
		if pg.ObserveSystem {
			if err := recoveryproof.ValidateWALGBinding(result); err != nil {
				return err
			}
		}
		if recoveryTarget.Type == model.RecoveryTargetTimestamp {
			// ValidateReport guarantees one observation. Bind it before running
			// any user query, then verify the same link when reading the report.
			observation := proofReport.Evidence[0]
			if err := pitr.ValidateBinding(result, observation.ID); err != nil {
				return err
			}
			pg.TimestampStartKey = observation.Attributes[pitr.StartKey]
		}
		if e.ObjectObserver != nil {
			reads, err := e.ObjectObserver.Seal(ctx)
			if err != nil {
				return err
			}
			candidate := result
			candidate.ObjectReads = slices.Clone(reads)
			candidate.ObjectReadsDigest = objectreads.ReadDigest(candidate)
			if err := objectreads.Validate(candidate); err != nil {
				return err
			}
			result.ObjectReads = candidate.ObjectReads
			result.ObjectReadsDigest = candidate.ObjectReadsDigest
		}
		probeReport, probeErr := RunProbes(ctx, result.Target.Type, e.Probes, pg)
		probeReport, temporalErr = filterExternalCheckReportByTime(
			result,
			probeReport,
			clock().UTC(),
			"probe execution",
		)
		probeErr = errors.Join(probeErr, temporalErr)
		artifactErr := appendCheckReportOutput(&result, probeReport)
		checkErr := appendChecks(&result.Checks, probeReport.Checks)
		probeErr = errors.Join(probeErr, artifactErr, checkErr)
		if probeErr == nil {
			proofTime = start.proof(clock)
		}
		return probeErr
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

func drillID(id string, startedAt time.Time) string {
	if id != "" {
		return id
	}
	return "drill-" + startedAt.UTC().Format("20060102T150405.000000000Z")
}

func hasFailedChecks(checks []model.Check) bool {
	for _, check := range checks {
		if check.Status == model.CheckStatusFailed {
			return true
		}
	}
	return false
}
