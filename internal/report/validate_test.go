package report

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/r314tive/pgdrill/internal/evidence/sqlproof"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/policy"
	"github.com/r314tive/pgdrill/internal/recoveryproof"
	"github.com/r314tive/pgdrill/internal/runspec"
)

func TestValidateRejectsMalformedCurrentReports(t *testing.T) {
	evidence := model.EvidenceRecord{
		ID:          "evidence-1",
		Kind:        model.EvidenceCheck,
		Source:      "test",
		CollectedAt: time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC),
	}
	tests := []struct {
		name   string
		mutate func(*model.DrillResult)
		want   string
	}{
		{name: "missing id", mutate: func(result *model.DrillResult) { result.ID = "" }, want: "id is required"},
		{name: "id control", mutate: func(result *model.DrillResult) { result.ID = "run\n1" }, want: "control characters"},
		{name: "attempt whitespace", mutate: func(result *model.DrillResult) { result.AttemptID = " attempt-1" }, want: "attempt_id"},
		{name: "invalid spec digest", mutate: func(result *model.DrillResult) { result.SpecDigest = "md5:no" }, want: "spec_digest must be a sha256"},
		{name: "missing spec", mutate: func(result *model.DrillResult) { result.Spec = nil }, want: "spec is required when spec_digest"},
		{name: "digest mismatch", mutate: func(result *model.DrillResult) { result.SpecDigest = "sha256:" + strings.Repeat("f", 64) }, want: "does not match spec digest"},
		{name: "mutated spec", mutate: func(result *model.DrillResult) { result.Spec.Source.Ref.Revision = "sha256:" + strings.Repeat("f", 64) }, want: "does not match spec digest"},
		{name: "unknown provider", mutate: func(result *model.DrillResult) { result.Provider = "future" }, want: "unsupported provider"},
		{name: "unknown target", mutate: func(result *model.DrillResult) { result.Target.Type = "future" }, want: "unsupported target type"},
		{name: "unknown recovery target", mutate: func(result *model.DrillResult) { result.RecoveryTarget.Type = "future" }, want: "unsupported recovery_target type"},
		{name: "missing started at", mutate: func(result *model.DrillResult) { result.StartedAt = time.Time{} }, want: "started_at is required"},
		{name: "reversed timestamps", mutate: func(result *model.DrillResult) { result.FinishedAt = result.StartedAt.Add(-time.Second) }, want: "finished_at must not be earlier"},
		{name: "unknown status", mutate: func(result *model.DrillResult) { result.Status = model.DrillStatusUnknown }, want: "unsupported terminal status"},
		{name: "backup id mismatch", mutate: func(result *model.DrillResult) { result.Backup.ID = "wal-g:other" }, want: "provider-scoped id"},
		{name: "backup provider id whitespace", mutate: func(result *model.DrillResult) { result.Backup.ProviderID = " base_1" }, want: "provider_id must not contain"},
		{name: "invalid backup lsn", mutate: func(result *model.DrillResult) { result.Backup.WALRange.StartLSN = "decimal" }, want: "invalid wal_range.start_lsn"},
		{name: "too many evidence records", mutate: func(result *model.DrillResult) {
			result.Evidence = make([]model.EvidenceRecord, model.MaxEvidenceRecordsPerReport+1)
		}, want: "evidence exceeds maximum count"},
		{name: "too many checks", mutate: func(result *model.DrillResult) {
			result.Checks = make([]model.Check, model.MaxChecksPerReport+1)
		}, want: "checks exceed maximum count"},
		{name: "too many operations", mutate: func(result *model.DrillResult) {
			result.Operations = make([]model.OperationCheckpoint, model.MaxOperationsPerReport+1)
		}, want: "operations exceed maximum count"},
		{name: "duplicate evidence", mutate: func(result *model.DrillResult) { result.Evidence = []model.EvidenceRecord{evidence, evidence} }, want: "duplicate evidence id"},
		{name: "missing evidence reference", mutate: func(result *model.DrillResult) {
			result.Checks = []model.Check{{Name: "sql", Status: model.CheckStatusPassed, EvidenceIDs: []string{"missing"}}}
		}, want: "references missing evidence"},
		{name: "unknown probe", mutate: func(result *model.DrillResult) {
			result.Checks = []model.Check{{Name: "sql", Probe: "future", Status: model.CheckStatusPassed}}
		}, want: "unsupported probe"},
		{name: "passed with failed check", mutate: func(result *model.DrillResult) {
			result.Checks = []model.Check{{Name: "sql", Status: model.CheckStatusFailed}}
		}, want: "passed report contains failed check"},
		{name: "passed with failure", mutate: func(result *model.DrillResult) {
			result.Failure = &model.DrillFailure{Stage: model.DrillStageProbeExecution, Message: "failed"}
		}, want: "passed report must not contain failure"},
		{name: "unknown failure stage", mutate: func(result *model.DrillResult) {
			result.Status = model.DrillStatusFailed
			result.Failure = &model.DrillFailure{Stage: "future", Message: "failed"}
		}, want: "unsupported stage"},
		{name: "command without payload", mutate: func(result *model.DrillResult) {
			result.Evidence = []model.EvidenceRecord{{ID: "command", Kind: model.EvidenceCommand, Source: "test", CollectedAt: evidence.CollectedAt}}
		}, want: "command evidence payload is required"},
		{name: "inconsistent command success", mutate: func(result *model.DrillResult) {
			result.Evidence = []model.EvidenceRecord{{
				ID:          "command",
				Kind:        model.EvidenceCommand,
				Source:      "test",
				CollectedAt: evidence.CollectedAt,
				Command: &model.CommandEvidence{
					Path:           "tool",
					StartedAt:      evidence.CollectedAt.Add(-time.Second),
					FinishedAt:     evidence.CollectedAt,
					DurationMillis: 1000,
					ExitStatus:     model.ExitStatus{Success: true},
				},
			}}
		}, want: "successful exit status is internally inconsistent"},
		{name: "oversized command stdout", mutate: func(result *model.DrillResult) {
			result.Evidence = []model.EvidenceRecord{validCommandEvidence(
				evidence.CollectedAt,
				strings.Repeat("x", model.MaxCommandEvidenceBytes+1),
			)}
		}, want: "stdout exceeds maximum evidence size"},
		{name: "invalid command stdout utf8", mutate: func(result *model.DrillResult) {
			result.Evidence = []model.EvidenceRecord{validCommandEvidence(
				evidence.CollectedAt,
				string([]byte{0xff}),
			)}
		}, want: "stdout must be valid UTF-8"},
		{name: "too many command args", mutate: func(result *model.DrillResult) {
			record := validCommandEvidence(evidence.CollectedAt, "")
			record.Command.Args = make([]string, model.MaxCommandArguments+1)
			result.Evidence = []model.EvidenceRecord{record}
		}, want: "args exceed maximum count"},
		{name: "too many command env entries", mutate: func(result *model.DrillResult) {
			record := validCommandEvidence(evidence.CollectedAt, "")
			record.Command.Env = make(map[string]string, model.MaxCommandEnvironmentEntries+1)
			for index := 0; index <= model.MaxCommandEnvironmentEntries; index++ {
				record.Command.Env[fmt.Sprintf("KEY_%d", index)] = "value"
			}
			result.Evidence = []model.EvidenceRecord{record}
		}, want: "env exceeds maximum count"},
		{name: "invalid command path utf8", mutate: func(result *model.DrillResult) {
			record := validCommandEvidence(evidence.CollectedAt, "")
			record.Command.Path = string([]byte{0xff})
			result.Evidence = []model.EvidenceRecord{record}
		}, want: "path must be valid UTF-8"},
		{name: "oversized command argument", mutate: func(result *model.DrillResult) {
			record := validCommandEvidence(evidence.CollectedAt, "")
			record.Command.Args = []string{strings.Repeat("x", model.MaxCommandArgumentBytes+1)}
			result.Evidence = []model.EvidenceRecord{record}
		}, want: "arg 0 exceeds maximum size"},
		{name: "invalid command environment name", mutate: func(result *model.DrillResult) {
			record := validCommandEvidence(evidence.CollectedAt, "")
			record.Command.Env = map[string]string{"BAD=NAME": "value"}
			result.Evidence = []model.EvidenceRecord{record}
		}, want: "env name"},
		{name: "oversized command environment value", mutate: func(result *model.DrillResult) {
			record := validCommandEvidence(evidence.CollectedAt, "")
			record.Command.Env = map[string]string{
				"NAME": strings.Repeat("x", model.MaxCommandEnvironmentValueBytes+1),
			}
			result.Evidence = []model.EvidenceRecord{record}
		}, want: "value exceeds maximum size"},
		{name: "oversized command exit error", mutate: func(result *model.DrillResult) {
			record := validCommandEvidence(evidence.CollectedAt, "")
			record.Command.ExitStatus = model.ExitStatus{
				Started:  true,
				Exited:   true,
				ExitCode: 1,
				Error:    strings.Repeat("x", model.MaxCommandErrorBytes+1),
			}
			result.Evidence = []model.EvidenceRecord{record}
		}, want: "exit status error exceeds maximum size"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := validTestResult()
			tt.mutate(&result)
			err := Validate(result)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected error containing %q, got %v", tt.want, err)
			}
		})
	}
}

func TestValidateProducedRequiresVersionedNativeProofLedger(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*model.DrillResult)
		want   string
	}{
		{
			name:   "missing build identity",
			mutate: func(result *model.DrillResult) { result.PGDrillVersion = "" },
			want:   "pgdrill_version is required",
		},
		{
			name:   "placeholder build identity",
			mutate: func(result *model.DrillResult) { result.PGDrillVersion = "x" },
			want:   "version.String() form",
		},
		{
			name: "missing build identity role",
			mutate: func(result *model.DrillResult) {
				stripProofRoleFromEvidence(result, model.ProofRoleBuildIdentity)
			},
			want: "exactly one build identity proof, got 0",
		},
		{
			name: "build identity evidence mismatch",
			mutate: func(result *model.DrillResult) {
				for index := range result.Evidence {
					if result.Evidence[index].Attributes[model.ProofRoleAttribute] == model.ProofRoleBuildIdentity {
						result.Evidence[index].Attributes["version"] = "x"
					}
				}
			},
			want: "must be pgdrill runtime evidence bound to pgdrill_version",
		},
		{
			name: "missing discovery role",
			mutate: func(result *model.DrillResult) {
				stripProofRoleFromEvidence(result, model.ProofRoleBackupDiscovery)
			},
			want: "requires backup discovery command proof",
		},
		{
			name: "wrong discovery operation",
			mutate: func(result *model.DrillResult) {
				for index := range result.Evidence {
					if result.Evidence[index].Attributes[model.ProofRoleAttribute] == model.ProofRoleBackupDiscovery {
						result.Evidence[index].Attributes["operation"] = "unrelated-command"
					}
				}
			},
			want: `must identify provider source and operation "backup-list"`,
		},
		{
			name: "missing provider version check role",
			mutate: func(result *model.DrillResult) {
				stripProofRoleFromChecks(result, model.ProofRoleProviderVersion)
			},
			want: "exactly one provider version check proof, got 0",
		},
		{
			name: "provider version evidence role mismatch",
			mutate: func(result *model.DrillResult) {
				stripProofRoleFromEvidence(result, model.ProofRoleProviderVersion)
			},
			want: "requires successful command evidence",
		},
		{
			name: "provider version missing",
			mutate: func(result *model.DrillResult) {
				for index := range result.Checks {
					if result.Checks[index].Attributes[model.ProofRoleAttribute] == model.ProofRoleProviderVersion {
						result.Checks[index].Attributes["version"] = ""
					}
				}
			},
			want: "requires expected tool and version attributes",
		},
		{
			name: "provider version wrong tool",
			mutate: func(result *model.DrillResult) {
				for index := range result.Checks {
					if result.Checks[index].Attributes[model.ProofRoleAttribute] == model.ProofRoleProviderVersion {
						result.Checks[index].Attributes["tool"] = string(model.ToolPSQL)
					}
				}
			},
			want: "requires expected tool and version attributes",
		},
		{
			name: "provider version does not match command proof",
			mutate: func(result *model.DrillResult) {
				for index := range result.Checks {
					if result.Checks[index].Attributes[model.ProofRoleAttribute] == model.ProofRoleProviderVersion {
						result.Checks[index].Attributes["version"] = "forged 999.0"
					}
				}
			},
			want: "does not match command evidence",
		},
		{
			name: "provider version attributes do not match command output",
			mutate: func(result *model.DrillResult) {
				for index := range result.Checks {
					check := &result.Checks[index]
					if check.Attributes[model.ProofRoleAttribute] != model.ProofRoleProviderVersion {
						continue
					}
					check.Attributes["version"] = "forged 999.0"
					for _, evidenceID := range check.EvidenceIDs {
						for evidenceIndex := range result.Evidence {
							if result.Evidence[evidenceIndex].ID == evidenceID {
								result.Evidence[evidenceIndex].Attributes["version"] = "forged 999.0"
							}
						}
					}
				}
			},
			want: "does not match command output",
		},
		{
			name: "missing catalog validation role",
			mutate: func(result *model.DrillResult) {
				stripProofRoleFromChecks(result, model.ProofRoleCatalogValidation)
				stripProofRoleFromEvidence(result, model.ProofRoleCatalogValidation)
			},
			want: "requires passed catalog validation command proof",
		},
		{
			name: "catalog validation wrong backup",
			mutate: func(result *model.DrillResult) {
				for index := range result.Evidence {
					if result.Evidence[index].Attributes[model.ProofRoleAttribute] == model.ProofRoleCatalogValidation {
						result.Evidence[index].Attributes[model.ProofBackupIDAttribute] = "wal-g:other"
					}
				}
			},
			want: "does not match selected backup",
		},
		{
			name: "catalog validation skipped",
			mutate: func(result *model.DrillResult) {
				for index := range result.Checks {
					if result.Checks[index].Attributes[model.ProofRoleAttribute] == model.ProofRoleCatalogValidation {
						result.Checks[index].Status = model.CheckStatusSkipped
					}
				}
			},
			want: "must pass",
		},
		{
			name: "missing restore execution role",
			mutate: func(result *model.DrillResult) {
				stripProofRoleFromEvidence(result, model.ProofRoleRestoreExecution)
			},
			want: "requires restore execution proof for operation",
		},
		{
			name: "missing postgres start role",
			mutate: func(result *model.DrillResult) {
				stripProofRoleFromEvidence(result, model.ProofRolePostgresStart)
			},
			want: "requires postgres start proof for operation",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := validTestResult()
			tt.mutate(&result)
			err := ValidateProduced(result)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ValidateProduced() error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestValidateProducedRejectsProbeEvidenceFromAnotherProofDomain(t *testing.T) {
	result := validTestResult()
	var startupEvidenceID string
	for index := range result.Evidence {
		record := &result.Evidence[index]
		if record.Attributes[model.ProofRoleAttribute] != model.ProofRolePostgresStart {
			continue
		}
		startupEvidenceID = record.ID
		record.Attributes[model.ProbeNameAttribute] = "select_1"
		break
	}
	if startupEvidenceID == "" {
		t.Fatal("test result has no postgres startup evidence")
	}
	for index := range result.Checks {
		check := &result.Checks[index]
		if check.Probe == model.ProbeSQL && check.Attributes[model.ProbeNameAttribute] == "select_1" {
			check.EvidenceIDs = []string{startupEvidenceID}
			break
		}
	}

	err := ValidateProduced(result)
	if err == nil || !strings.Contains(err.Error(), "belongs to assurance proof role") {
		t.Fatalf("ValidateProduced(probe reusing startup proof) error = %v", err)
	}
}

func TestValidateProducedRejectsProbeEvidenceSharedWithNonProbeCheck(t *testing.T) {
	result := validTestResult()
	probeEvidenceID := result.Checks[0].EvidenceIDs[0]
	result.Checks = append(result.Checks, model.Check{
		Name:        "diagnostic",
		Status:      model.CheckStatusPassed,
		EvidenceIDs: []string{probeEvidenceID},
	})

	err := ValidateProduced(result)
	if err == nil || !strings.Contains(err.Error(), "shares evidence") {
		t.Fatalf("ValidateProduced(probe and non-probe sharing evidence) error = %v", err)
	}
}

func TestValidateProducedRejectsEvidenceReusedByDistinctProbes(t *testing.T) {
	result := validTestResult()
	descriptor := model.ProbeDescriptor{Type: model.ProbePGDump, Name: "schema_dump"}
	result.Spec.ProbeProfile.Probes = append(result.Spec.ProbeProfile.Probes, descriptor)
	probeEvidenceID := result.Checks[0].EvidenceIDs[0]
	delete(result.Evidence[0].Attributes, model.ProbeTypeAttribute)
	result.Checks = append(result.Checks, model.Check{
		Name:        "schema_dump",
		Probe:       descriptor.Type,
		Status:      model.CheckStatusPassed,
		EvidenceIDs: []string{probeEvidenceID},
		Attributes:  map[string]string{model.ProbeNameAttribute: descriptor.Name},
	})

	err := validateRequiredProbes(result)
	if err == nil || !strings.Contains(err.Error(), "bound to another probe") {
		t.Fatalf("ValidateProduced(distinct probes sharing evidence) error = %v", err)
	}
}

func TestBackupDiscoveryOperationMatchesBarmanProfiles(t *testing.T) {
	for _, operation := range []string{"list-backups", "list-backup"} {
		t.Run(operation, func(t *testing.T) {
			result := validTestResult()
			result.Provider = model.ProviderBarman
			result.Backup.ID = "barman:main/base_1"
			result.Backup.Provider = model.ProviderBarman
			result.Backup.ProviderID = "main/base_1"
			result = attachTestSpec(result)
			for index := range result.Evidence {
				switch result.Evidence[index].Attributes[model.ProofRoleAttribute] {
				case model.ProofRoleBackupDiscovery:
					result.Evidence[index].Attributes["operation"] = operation
				case model.ProofRoleCatalogValidation:
					result.Evidence[index].Attributes["operation"] = "barman-show-backup"
				}
			}
			for index := range result.Checks {
				if result.Checks[index].Attributes[model.ProofRoleAttribute] != model.ProofRoleCatalogValidation {
					continue
				}
				result.Checks[index].Attributes["operation"] = "barman-show-backup"
				result.Checks[index].Attributes["backup_provider_id"] = result.Backup.ProviderID
				delete(result.Checks[index].Attributes, "scope")
			}
			if err := ValidateProduced(result); err != nil {
				t.Fatalf("ValidateProduced(Barman %q) error = %v", operation, err)
			}
		})
	}
	if backupDiscoveryOperationMatches(model.ProviderBarman, "check") {
		t.Fatal("unrelated Barman operation was accepted as discovery proof")
	}
}

func TestValidateProducedRequiresProofForEveryRestoreOperation(t *testing.T) {
	result := validTestResult()
	insertNativeRestoreOperation(t, &result, "restore-extra")

	err := ValidateProduced(result)
	if err == nil || !strings.Contains(err.Error(), `requires restore execution proof for operation "restore-extra"`) {
		t.Fatalf("ValidateProduced(missing second restore proof) error = %v", err)
	}
}

func TestValidateProducedRejectsDuplicateRestoreOperationNames(t *testing.T) {
	result := validTestResult()
	name := result.Operations[1].Operation.Name
	insertNativeRestoreOperation(t, &result, name)

	err := ValidateProduced(result)
	want := fmt.Sprintf("duplicate restore operation name %q", name)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("ValidateProduced(duplicate restore operation name) error = %v", err)
	}
}

func insertNativeRestoreOperation(t *testing.T, result *model.DrillResult, name string) {
	t.Helper()

	identity := result.Operations[0].Operation.Identity
	extraOperation, err := model.NewOperation(
		identity,
		model.DrillStageRestoreExecution,
		model.OperationRestoreStep,
		name,
		2,
	)
	if err != nil {
		t.Fatalf("NewOperation(extra restore) error = %v", err)
	}
	startOperation, err := model.NewOperation(
		identity,
		model.DrillStagePostgresStart,
		model.OperationPostgresStart,
		"start-postgres",
		3,
	)
	if err != nil {
		t.Fatalf("NewOperation(start) error = %v", err)
	}
	cleanupOperation, err := model.NewOperation(
		identity,
		model.DrillStageTargetCleanup,
		model.OperationTargetCleanup,
		"cleanup-target",
		4,
	)
	if err != nil {
		t.Fatalf("NewOperation(cleanup) error = %v", err)
	}
	extraCheckpoint := result.Operations[1]
	extraCheckpoint.Operation = extraOperation
	extraCheckpoint.StartedAt = result.Operations[1].UpdatedAt
	extraCheckpoint.UpdatedAt = result.Operations[2].StartedAt
	startCheckpoint := result.Operations[2]
	startCheckpoint.Operation = startOperation
	cleanupCheckpoint := result.Operations[3]
	cleanupCheckpoint.Operation = cleanupOperation
	result.Operations = []model.OperationCheckpoint{
		result.Operations[0],
		result.Operations[1],
		extraCheckpoint,
		startCheckpoint,
		cleanupCheckpoint,
	}
}

func TestValidateProducedRejectsNativeProofChecksInManagedProfile(t *testing.T) {
	result := validManagedTestResult()
	result.Checks = append(result.Checks, model.Check{
		Name:   "misleading-native-proof",
		Status: model.CheckStatusPassed,
		Attributes: map[string]string{
			model.ProofSchemaAttribute:   model.CurrentAssuranceProofSchema,
			model.ProofRoleAttribute:     model.ProofRoleProviderVersion,
			model.ProofProviderAttribute: "",
		},
	})
	if err := ValidateProduced(result); err == nil ||
		!strings.Contains(err.Error(), "managed report contains assurance proof check role") {
		t.Fatalf("ValidateProduced(managed native proof check) error = %v", err)
	}
}

func TestCanonicalBuildIdentity(t *testing.T) {
	for _, value := range []string{
		"pgdrill 0.0.0 (unknown, unknown)",
		"pgdrill v0.3.0-dev (03913ec, 2026-08-20T12:00:00Z)",
		"pgdrill v0.3.0-dev.dirty (0123456789abcdef0123456789abcdef01234567-dirty, 2026-08-20T17:00:00+05:00)",
	} {
		if err := validateCanonicalBuildIdentity(value); err != nil {
			t.Errorf("validateCanonicalBuildIdentity(%q) error = %v", value, err)
		}
	}
	for _, value := range []string{
		"x",
		"pgdrill v0.3.0-dev (unknown, unknown)",
		"pgdrill v0.3.0-dev (NOTHEX, 2026-08-20T12:00:00Z)",
		"pgdrill v0.3.0-dev (03913ec, yesterday)",
	} {
		if err := validateCanonicalBuildIdentity(value); err == nil {
			t.Errorf("validateCanonicalBuildIdentity(%q) unexpectedly succeeded", value)
		}
	}
}

func TestValidateReaderContractKeepsStrictV2WithoutV3AssuranceLedger(t *testing.T) {
	result := strictV2TestResult()
	if err := ValidateReaderContract(result); err != nil {
		t.Fatalf("ValidateReaderContract(strict v2 without v3 proof ledger) error = %v", err)
	}
}

func TestV3ReaderRetainsElapsedPolicyContract(t *testing.T) {
	r, err := ReadJSONFile("../../examples/pitr-report.json")
	if err != nil {
		t.Fatal(err)
	}
	elapsed := int64(900*time.Millisecond + time.Nanosecond)
	eval, err := policy.Evaluate(r.Spec.Policy, r.RecoveryTarget, policy.Facts{
		StartedAt: r.StartedAt, EvaluatedAt: r.PolicyEvaluation.EvaluatedAt,
		RecoveryProvenAt: *r.PolicyEvaluation.RecoveryProvenAt, RecoveryElapsedNanos: &elapsed,
		Backup: r.Backup, Operations: r.Operations,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.PolicyEvaluation = &eval
	if err := ValidateReaderContract(r); err != nil {
		t.Fatalf("v3 with elapsed RTO: %v", err)
	}
	r.SchemaVersion = model.ReportSchemaV2
	if err := ValidateReaderContract(r); err == nil || !strings.Contains(err.Error(), "policy_evaluation must use") {
		t.Fatalf("v2 with elapsed RTO: %v", err)
	}
	r.SchemaVersion = model.ReportSchemaV3
	*r.PolicyEvaluation.RecoveryElapsedNanos = elapsed - 1
	if err := ValidateReaderContract(r); err == nil || !strings.Contains(err.Error(), "does not match report facts") {
		t.Fatalf("v3 with altered elapsed RTO: %v", err)
	}
}

func TestValidateReaderContractRejectsTamperedV2(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*model.DrillResult)
		want   string
	}{
		{
			name: "missing recovery proof",
			mutate: func(result *model.DrillResult) {
				checks := result.Checks[:0]
				for _, check := range result.Checks {
					if check.Name != recoveryproof.CheckName {
						checks = append(checks, check)
					}
				}
				result.Checks = checks
			},
			want: "requires exactly one recovery target proof check",
		},
		{
			name: "missing required probe",
			mutate: func(result *model.DrillResult) {
				checks := result.Checks[:0]
				for _, check := range result.Checks {
					if check.Probe == "" {
						checks = append(checks, check)
					}
				}
				result.Checks = checks
			},
			want: "does not prove required probe",
		},
		{
			name: "incomplete operations",
			mutate: func(result *model.DrillResult) {
				result.Operations[1].State = model.OperationStateUnknown
			},
			want: "passed report operation",
		},
		{
			name:   "missing policy evaluation",
			mutate: func(result *model.DrillResult) { result.PolicyEvaluation = nil },
			want:   "policy_evaluation is required",
		},
		{
			name: "tampered policy facts",
			mutate: func(result *model.DrillResult) {
				observed := *result.PolicyEvaluation.Verdicts[0].ObservedMillis + 1
				result.PolicyEvaluation.Verdicts[0].ObservedMillis = &observed
			},
			want: "does not match report facts",
		},
		{
			name: "nested timestamp outside report",
			mutate: func(result *model.DrillResult) {
				result.Evidence[0].CollectedAt = result.StartedAt.Add(-time.Nanosecond)
			},
			want: "collected_at must not be earlier than report started_at",
		},
		{
			name: "legacy nested operation schema",
			mutate: func(result *model.DrillResult) {
				result.Operations[0].SchemaVersion = model.LegacyOperationCheckpointSchemaVersion
			},
			want: "produced report operation 0 must use schema_version",
		},
		{
			name: "failure without details",
			mutate: func(result *model.DrillResult) {
				result.Status = model.DrillStatusFailed
				result.Failure = nil
			},
			want: "failed report requires failure details",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := strictV2TestResult()
			test.mutate(&result)
			err := ValidateReaderContract(result)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ValidateReaderContract(tampered v2) error = %v, want %q", err, test.want)
			}
		})
	}
}

func strictV2TestResult() model.DrillResult {
	result := validTestResult()
	result.SchemaVersion = model.ReportSchemaV2
	result.PGDrillVersion = ""
	document := *result.Spec
	document.Policy = model.RecoveryPolicy{MaximumRTO: "1m"}
	spec, err := runspec.New(document)
	if err != nil {
		panic(err)
	}
	canonical := spec.Document()
	result.Spec = &canonical
	result.SpecDigest = spec.Digest()
	result.Operations = successfulNativeTestOperations(result)
	recoveryProvenAt := result.StartedAt.Add(30 * time.Second)
	evaluation, err := policy.EvaluateLegacyMilliseconds(
		canonical.Policy,
		canonical.RecoveryTarget,
		policy.Facts{
			StartedAt:        result.StartedAt,
			EvaluatedAt:      result.FinishedAt,
			RecoveryProvenAt: recoveryProvenAt,
			Backup:           result.Backup,
			Operations:       result.Operations,
		},
	)
	if err != nil {
		panic(err)
	}
	result.PolicyEvaluation = &evaluation
	for _, role := range []string{
		model.ProofRoleBuildIdentity,
		model.ProofRoleProviderVersion,
		model.ProofRoleBackupDiscovery,
		model.ProofRoleCatalogValidation,
		model.ProofRoleRestoreExecution,
		model.ProofRolePostgresStart,
	} {
		stripProofRoleFromEvidence(&result, role)
		stripProofRoleFromChecks(&result, role)
	}
	return result
}

func stripProofRoleFromEvidence(result *model.DrillResult, role string) {
	for index := range result.Evidence {
		if result.Evidence[index].Attributes[model.ProofRoleAttribute] != role {
			continue
		}
		attributes := make(map[string]string, len(result.Evidence[index].Attributes))
		for key, value := range result.Evidence[index].Attributes {
			attributes[key] = value
		}
		delete(attributes, model.ProofSchemaAttribute)
		delete(attributes, model.ProofRoleAttribute)
		delete(attributes, model.ProofProviderAttribute)
		delete(attributes, model.ProofBackupIDAttribute)
		delete(attributes, model.ProofOperationAttribute)
		result.Evidence[index].Attributes = attributes
	}
}

func stripProofRoleFromChecks(result *model.DrillResult, role string) {
	for index := range result.Checks {
		if result.Checks[index].Attributes[model.ProofRoleAttribute] != role {
			continue
		}
		attributes := make(map[string]string, len(result.Checks[index].Attributes))
		for key, value := range result.Checks[index].Attributes {
			attributes[key] = value
		}
		delete(attributes, model.ProofSchemaAttribute)
		delete(attributes, model.ProofRoleAttribute)
		delete(attributes, model.ProofProviderAttribute)
		delete(attributes, model.ProofBackupIDAttribute)
		delete(attributes, model.ProofOperationAttribute)
		result.Checks[index].Attributes = attributes
	}
}

func TestValidateAllowsLegacyFailureWithoutDetails(t *testing.T) {
	result := validTestResult()
	result.Status = model.DrillStatusFailed
	if err := Validate(result); err != nil {
		t.Fatalf("validate legacy failure: %v", err)
	}
}

func TestValidateRequiresCoherentRecoveryPolicyEvaluation(t *testing.T) {
	recoveryPolicy := model.RecoveryPolicy{MaximumRTO: "10m"}
	result := testResultWithPolicy(t, recoveryPolicy, time.Time{})

	t.Run("missing", func(t *testing.T) {
		broken := result
		broken.PolicyEvaluation = nil
		if err := Validate(broken); err == nil || !strings.Contains(err.Error(), "policy_evaluation is required") {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("blocking passed report", func(t *testing.T) {
		if verdict := result.PolicyEvaluation.BlockingVerdicts(); len(verdict) != 1 || verdict[0].Status != model.PolicyVerdictUnknown {
			t.Fatalf("unexpected blocking verdicts %#v", verdict)
		}
		if err := Validate(result); err == nil || !strings.Contains(err.Error(), "passed report contains blocking policy verdict") {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("limit drift", func(t *testing.T) {
		passing := testResultWithPolicy(t, recoveryPolicy, result.StartedAt.Add(30*time.Second))
		changed := int64((9 * time.Minute).Milliseconds())
		passing.PolicyEvaluation.Verdicts[0].LimitMillis = &changed
		if err := Validate(passing); err == nil || !strings.Contains(err.Error(), "does not match spec policy") {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("evaluation after finish", func(t *testing.T) {
		passing := testResultWithPolicy(t, recoveryPolicy, result.StartedAt.Add(30*time.Second))
		passing.PolicyEvaluation.EvaluatedAt = passing.FinishedAt.Add(time.Second)
		if err := Validate(passing); err == nil || !strings.Contains(err.Error(), "must not be later than finished_at") {
			t.Fatalf("Validate() error = %v", err)
		}
	})
}

func TestValidateProducedRequiresNativeBackupAndProbeProof(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*model.DrillResult)
		want   string
	}{
		{
			name: "missing native backup",
			mutate: func(result *model.DrillResult) {
				result.Backup = model.Backup{}
			},
			want: "backup is required for a passed report",
		},
		{
			name: "missing checks",
			mutate: func(result *model.DrillResult) {
				result.Checks = nil
			},
			want: `does not prove required probe "select_1"`,
		},
		{
			name: "passing probe without evidence",
			mutate: func(result *model.DrillResult) {
				result.Checks[0].EvidenceIDs = nil
			},
			want: "has no evidence references",
		},
		{
			name: "missing binding",
			mutate: func(result *model.DrillResult) {
				result.Checks[0].Attributes = nil
			},
			want: `missing attribute "probe_name"`,
		},
		{
			name: "undeclared binding",
			mutate: func(result *model.DrillResult) {
				result.Checks[0].Attributes = map[string]string{model.ProbeNameAttribute: "other-query"}
			},
			want: "not declared by the drill spec",
		},
		{
			name: "conflicting evidence probe type",
			mutate: func(result *model.DrillResult) {
				result.Evidence[0].Attributes[model.ProbeTypeAttribute] = string(model.ProbePGDump)
			},
			want: "with probe type",
		},
		{
			name: "no passing proof",
			mutate: func(result *model.DrillResult) {
				result.Checks[0].Status = model.CheckStatusWarning
			},
			want: `does not prove required probe "select_1"`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := validTestResult()
			test.mutate(&result)
			err := ValidateProduced(result)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ValidateProduced() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateProducedRequiresAuthenticRecoveryTargetProof(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*model.DrillResult)
		want   string
	}{
		{
			name: "missing proof",
			mutate: func(result *model.DrillResult) {
				checks := result.Checks[:0]
				for _, check := range result.Checks {
					if check.Name != recoveryproof.CheckName {
						checks = append(checks, check)
					}
				}
				result.Checks = checks
			},
			want: "requires exactly one recovery target proof check",
		},
		{
			name: "tampered observation",
			mutate: func(result *model.DrillResult) {
				for index := range result.Evidence {
					record := &result.Evidence[index]
					if record.Source != recoveryproof.EvidenceSource {
						continue
					}
					record.Command.Stdout = strings.Replace(
						record.Command.Stdout,
						`"in_recovery":false`,
						`"in_recovery":true`,
						1,
					)
					record.Command.StdoutBytes = int64(len(record.Command.Stdout))
					return
				}
				t.Fatal("test result has no recovery target proof evidence")
			},
			want: "latest recovery is still in progress",
		},
		{
			name: "tampered proof attributes",
			mutate: func(result *model.DrillResult) {
				for index := range result.Checks {
					if result.Checks[index].Name == recoveryproof.CheckName {
						result.Checks[index].Attributes[recoveryproof.RecoveryStateAttribute] = "paused_at_target"
						return
					}
				}
				t.Fatal("test result has no recovery target proof check")
			},
			want: "attributes do not match retained observation",
		},
		{
			name: "truncated observation",
			mutate: func(result *model.DrillResult) {
				for index := range result.Evidence {
					if result.Evidence[index].Source == recoveryproof.EvidenceSource {
						result.Evidence[index].Command.StdoutTruncated = true
						return
					}
				}
				t.Fatal("test result has no recovery target proof evidence")
			},
			want: "requires complete successful command evidence",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := validTestResult()
			test.mutate(&result)
			err := ValidateProduced(result)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ValidateProduced() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateReaderContractRequiresRecoveryProofSinceV2(t *testing.T) {
	result := validTestResult()
	checks := result.Checks[:0]
	for _, check := range result.Checks {
		if check.Name != recoveryproof.CheckName {
			checks = append(checks, check)
		}
	}
	result.Checks = checks

	for _, schema := range []string{model.CurrentReportSchemaVersion, model.ReportSchemaV5, model.ReportSchemaV4, model.ReportSchemaV3, model.ReportSchemaV2} {
		result.SchemaVersion = schema
		if err := ValidateReaderContract(result); err == nil ||
			!strings.Contains(err.Error(), "requires exactly one recovery target proof check") {
			t.Fatalf("ValidateReaderContract(%s without recovery proof) error = %v", schema, err)
		}
	}

	for _, schema := range []string{model.PriorReportSchemaVersion, model.LegacyReportSchemaVersion} {
		result.SchemaVersion = schema
		if err := ValidateReaderContract(result); err != nil {
			t.Fatalf("ValidateReaderContract(%s relaxed compatibility) error = %v", schema, err)
		}
	}
}

func TestValidateRequiredProbesRejectsSharedEvidence(t *testing.T) {
	result := validTestResult()
	result.Spec.ProbeProfile.Probes = append(
		result.Spec.ProbeProfile.Probes,
		model.ProbeDescriptor{Type: model.ProbePGDump, Name: "schema_dump"},
	)
	result.Checks = append(result.Checks, model.Check{
		Name:        "schema_dump",
		Probe:       model.ProbePGDump,
		Status:      model.CheckStatusPassed,
		EvidenceIDs: []string{"probe:select-1"},
		Attributes:  map[string]string{model.ProbeNameAttribute: "schema_dump"},
	})

	if err := validateRequiredProbes(result); err == nil ||
		!strings.Contains(err.Error(), "bound to another probe") {
		t.Fatalf("validateRequiredProbes() error = %v, want shared-evidence rejection", err)
	}
}

func TestValidateProducedRequiresCompleteSuccessfulOperationGraph(t *testing.T) {
	native := validTestResult()
	for index, checkpoint := range native.Operations {
		t.Run("native without "+checkpoint.Operation.Name, func(t *testing.T) {
			result := native
			result.Operations = append([]model.OperationCheckpoint(nil), native.Operations...)
			result.Operations = append(result.Operations[:index], result.Operations[index+1:]...)
			if err := ValidateProduced(result); err == nil || !strings.Contains(err.Error(), "passed native report") {
				t.Fatalf("ValidateProduced() error = %v", err)
			}
		})
	}
	t.Run("native empty", func(t *testing.T) {
		result := native
		result.Operations = nil
		if err := ValidateProduced(result); err == nil || !strings.Contains(err.Error(), "passed native report") {
			t.Fatalf("ValidateProduced() error = %v", err)
		}
	})

	managed := validManagedTestResult()
	for index, checkpoint := range managed.Operations {
		t.Run("managed without "+checkpoint.Operation.Name, func(t *testing.T) {
			result := managed
			result.Operations = append([]model.OperationCheckpoint(nil), managed.Operations...)
			result.Operations = append(result.Operations[:index], result.Operations[index+1:]...)
			if err := ValidateProduced(result); err == nil || !strings.Contains(err.Error(), "passed managed report") {
				t.Fatalf("ValidateProduced() error = %v", err)
			}
		})
	}
}

func TestValidateProducedRequiresChronologicalRecoveryProof(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*model.DrillResult)
		want   string
	}{
		{
			name: "stale required probe evidence",
			mutate: func(result *model.DrillResult) {
				result.Evidence[0].CollectedAt = result.StartedAt.Add(3 * time.Second)
			},
			want: "collected before successful start completion",
		},
		{
			name: "overlapping operations",
			mutate: func(result *model.DrillResult) {
				result.Operations[1].StartedAt = result.Operations[0].UpdatedAt.Add(-time.Nanosecond)
			},
			want: "started before operation",
		},
		{
			name: "proof after cleanup start",
			mutate: func(result *model.DrillResult) {
				provenAt := result.Operations[len(result.Operations)-1].StartedAt.Add(time.Nanosecond)
				result.PolicyEvaluation.RecoveryProvenAt = &provenAt
			},
			want: "must not be later than cleanup start",
		},
		{
			name: "evaluation before cleanup completion",
			mutate: func(result *model.DrillResult) {
				result.PolicyEvaluation.EvaluatedAt = result.Operations[len(result.Operations)-1].UpdatedAt.Add(-time.Nanosecond)
			},
			want: "must not be earlier than cleanup completion",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := validTestResult()
			test.mutate(&result)
			if err := ValidateProduced(result); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ValidateProduced() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateProducedRejectsUnavailableOrMissingPassedBackup(t *testing.T) {
	for _, status := range []model.BackupStatus{
		model.BackupStatusUnknown,
		model.BackupStatusWaitingForWAL,
		model.BackupStatusRunning,
		model.BackupStatusFailed,
		model.BackupStatusInvalid,
	} {
		t.Run(string(status), func(t *testing.T) {
			result := validTestResult()
			result.Backup.Status = status
			if err := ValidateProduced(result); err == nil || !strings.Contains(err.Error(), "must be available") {
				t.Fatalf("ValidateProduced() error = %v", err)
			}
		})
	}

	managed := validManagedTestResult()
	managed.Backup = model.Backup{}
	if err := ValidateProduced(managed); err == nil || !strings.Contains(err.Error(), "backup is required for a passed report") {
		t.Fatalf("ValidateProduced(managed without backup) error = %v", err)
	}
}

func TestValidateProducedBindsRecoveryProofToStartAndProbeEvidence(t *testing.T) {
	tests := []struct {
		name     string
		provenAt time.Duration
	}{
		{name: "before postgres start completion", provenAt: 5 * time.Second},
		{name: "before required probe evidence", provenAt: 10 * time.Second},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := validTestResult()
			provenAt := result.StartedAt.Add(test.provenAt)
			evaluation, err := policy.Evaluate(
				result.Spec.Policy,
				result.RecoveryTarget,
				policy.Facts{
					StartedAt:        result.StartedAt,
					EvaluatedAt:      result.FinishedAt,
					RecoveryProvenAt: provenAt,
					Backup:           result.Backup,
					Operations:       result.Operations,
				},
			)
			if err != nil {
				t.Fatalf("policy.Evaluate() error = %v", err)
			}
			result.PolicyEvaluation = &evaluation
			if err := ValidateProduced(result); err == nil || !strings.Contains(err.Error(), "must not precede retained start and probe proof") {
				t.Fatalf("ValidateProduced() error = %v", err)
			}
		})
	}
}

func TestValidateProducedRecomputesPolicyFactsWithoutMutatingMessages(t *testing.T) {
	result := testResultWithPolicy(
		t,
		model.RecoveryPolicy{MaximumRTO: "2m"},
		validTestResult().StartedAt.Add(30*time.Second),
	)
	originalMessage := result.PolicyEvaluation.Verdicts[0].Message
	if err := ValidateProduced(result); err != nil {
		t.Fatalf("ValidateProduced() error = %v", err)
	}
	if got := result.PolicyEvaluation.Verdicts[0].Message; got != originalMessage {
		t.Fatalf("validator mutated verdict message: got %q, want %q", got, originalMessage)
	}

	result.PolicyEvaluation.Verdicts[0].Message = "operator-facing wording may differ"
	if err := ValidateProduced(result); err != nil {
		t.Fatalf("ValidateProduced(message-only change) error = %v", err)
	}

	tampered := int64(time.Second.Milliseconds())
	result.PolicyEvaluation.Verdicts[0].ObservedMillis = &tampered
	if err := ValidateProduced(result); err == nil || !strings.Contains(err.Error(), "does not match report facts") {
		t.Fatalf("ValidateProduced(tampered observation) error = %v", err)
	}
}

func TestValidateProducedBoundsNestedTimestamps(t *testing.T) {
	operationResult := validTestResult()

	tests := []struct {
		name   string
		result model.DrillResult
		mutate func(*model.DrillResult)
		want   string
	}{
		{
			name:   "operation before report",
			result: operationResult,
			mutate: func(result *model.DrillResult) {
				result.Operations[0].StartedAt = result.StartedAt.Add(-time.Nanosecond)
			},
			want: "operation \"prepare-target\" started_at",
		},
		{
			name:   "operation after report",
			result: operationResult,
			mutate: func(result *model.DrillResult) {
				result.Operations[0].UpdatedAt = result.FinishedAt.Add(time.Nanosecond)
			},
			want: "operation \"prepare-target\" updated_at",
		},
		{
			name:   "evidence before report",
			result: validTestResult(),
			mutate: func(result *model.DrillResult) {
				result.Evidence = []model.EvidenceRecord{{
					ID:          "early",
					Kind:        model.EvidenceCheck,
					Source:      "test",
					CollectedAt: result.StartedAt.Add(-time.Nanosecond),
				}}
			},
			want: "collected_at must not be earlier",
		},
		{
			name:   "evidence after report",
			result: validTestResult(),
			mutate: func(result *model.DrillResult) {
				result.Evidence = []model.EvidenceRecord{{
					ID:          "late",
					Kind:        model.EvidenceCheck,
					Source:      "test",
					CollectedAt: result.FinishedAt.Add(time.Nanosecond),
				}}
			},
			want: "collected_at must not be later",
		},
		{
			name:   "command before report",
			result: validTestResult(),
			mutate: func(result *model.DrillResult) {
				record := validCommandEvidence(result.StartedAt.Add(time.Second), "")
				record.Command.StartedAt = result.StartedAt.Add(-time.Nanosecond)
				record.Command.DurationMillis = 1000
				result.Evidence = []model.EvidenceRecord{record}
			},
			want: "command started_at must not be earlier",
		},
		{
			name:   "command after collection",
			result: validTestResult(),
			mutate: func(result *model.DrillResult) {
				record := validCommandEvidence(result.StartedAt.Add(time.Second), "")
				record.Command.FinishedAt = record.CollectedAt.Add(time.Nanosecond)
				result.Evidence = []model.EvidenceRecord{record}
			},
			want: "command finished_at must not be later than evidence collected_at",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := test.result
			result.Operations = append([]model.OperationCheckpoint(nil), result.Operations...)
			test.mutate(&result)
			err := ValidateProduced(result)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ValidateProduced() error = %v, want %q", err, test.want)
			}
		})
	}
}

func validCommandEvidence(collectedAt time.Time, stdout string) model.EvidenceRecord {
	return model.EvidenceRecord{
		ID:          "command",
		Kind:        model.EvidenceCommand,
		Source:      "test",
		CollectedAt: collectedAt,
		Command: &model.CommandEvidence{
			Path:           "tool",
			StartedAt:      collectedAt.Add(-time.Second),
			FinishedAt:     collectedAt,
			DurationMillis: 1000,
			ExitStatus: model.ExitStatus{
				Started:  true,
				Exited:   true,
				Success:  true,
				ExitCode: 0,
			},
			Stdout:      stdout,
			StdoutBytes: int64(len(stdout)),
		},
	}
}

func testResultWithPolicy(t *testing.T, recoveryPolicy model.RecoveryPolicy, recoveryProvenAt time.Time) model.DrillResult {
	t.Helper()
	result := validTestResult()
	document := *result.Spec
	document.Policy = recoveryPolicy
	spec, err := runspec.New(document)
	if err != nil {
		t.Fatalf("runspec.New() error = %v", err)
	}
	canonical := spec.Document()
	result.Spec = &canonical
	result.SpecDigest = spec.Digest()
	result.Operations = successfulNativeTestOperations(result)
	var elapsed *int64
	if recoveryPolicy.MaximumRTO != "" && !recoveryProvenAt.IsZero() {
		n := recoveryProvenAt.Sub(result.StartedAt).Nanoseconds()
		elapsed = &n
	}
	evaluation, err := policy.Evaluate(recoveryPolicy, result.RecoveryTarget, policy.Facts{
		RecoveryElapsedNanos: elapsed,
		StartedAt:            result.StartedAt,
		EvaluatedAt:          result.FinishedAt,
		RecoveryProvenAt:     recoveryProvenAt,
		Backup:               result.Backup,
		Operations:           result.Operations,
	})
	if err != nil {
		t.Fatalf("policy.Evaluate() error = %v", err)
	}
	result.PolicyEvaluation = &evaluation
	return result
}

func TestValidateChecksOperationIdentityAndTerminalState(t *testing.T) {
	result := validTestResult()
	operation, err := model.NewOperation(model.AttemptIdentity{
		RunID:      result.ID,
		AttemptID:  result.AttemptID,
		SpecDigest: result.SpecDigest,
	}, model.DrillStageTargetPreparation, model.OperationTargetPrepare, "prepare-target", 0)
	if err != nil {
		t.Fatalf("NewOperation() error = %v", err)
	}
	now := result.StartedAt
	checkpoint := model.OperationCheckpoint{
		SchemaVersion: model.CurrentOperationCheckpointSchemaVersion,
		Operation:     operation,
		State:         model.OperationStateSucceeded,
		StartedAt:     now,
		UpdatedAt:     now,
	}
	result.Operations = []model.OperationCheckpoint{checkpoint}
	if err := Validate(result); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	result.Operations[0].State = model.OperationStateFailed
	result.Operations[0].Reconciled = true
	if err := Validate(result); err == nil || !strings.Contains(err.Error(), "passed report operation") {
		t.Fatalf("Validate(failed operation) error = %v", err)
	}
	result.Operations[0] = checkpoint
	result.Operations = append(result.Operations, checkpoint)
	if err := Validate(result); err == nil || !strings.Contains(err.Error(), "duplicate operation key") {
		t.Fatalf("Validate(duplicate operation) error = %v", err)
	}
}

func TestValidateChecksArtifactProvenance(t *testing.T) {
	result := validTestResult()
	metadata, err := model.NewArtifactMetadata("application/yaml", model.ArtifactRetentionHistory, model.ArtifactRedactionNotRequired)
	if err != nil {
		t.Fatalf("NewArtifactMetadata() error = %v", err)
	}
	ref, err := model.NewArtifactRef(
		"sha256:"+strings.Repeat("a", 64),
		"report.json.artifacts/sha256/aa/"+strings.Repeat("a", 64),
		1024,
		metadata,
	)
	if err != nil {
		t.Fatalf("NewArtifactRef() error = %v", err)
	}
	result.Artifacts = []model.ArtifactRef{ref}
	result.Evidence = append(result.Evidence, model.EvidenceRecord{
		ID:          "manifest",
		Kind:        model.EvidenceRuntime,
		Source:      "cnpg",
		CollectedAt: result.StartedAt,
		ArtifactIDs: []string{ref.ID},
	})
	if err := Validate(result); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	t.Run("missing", func(t *testing.T) {
		broken := result
		broken.Evidence = append([]model.EvidenceRecord(nil), result.Evidence...)
		broken.Evidence[len(broken.Evidence)-1].ArtifactIDs = []string{"sha256:" + strings.Repeat("b", 64)}
		if err := Validate(broken); err == nil || !strings.Contains(err.Error(), "references missing artifact") {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("orphan", func(t *testing.T) {
		broken := result
		broken.Evidence = append([]model.EvidenceRecord(nil), result.Evidence...)
		broken.Evidence[len(broken.Evidence)-1].ArtifactIDs = nil
		if err := Validate(broken); err == nil || !strings.Contains(err.Error(), "not referenced by evidence") {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("duplicate", func(t *testing.T) {
		broken := result
		broken.Artifacts = []model.ArtifactRef{ref, ref}
		if err := Validate(broken); err == nil || !strings.Contains(err.Error(), "duplicate artifact id") {
			t.Fatalf("Validate() error = %v", err)
		}
	})
}

func TestJSONFileSinkRejectsNonTerminalOperation(t *testing.T) {
	result := validTestResult()
	operation, err := model.NewOperation(model.AttemptIdentity{
		RunID:      result.ID,
		AttemptID:  result.AttemptID,
		SpecDigest: result.SpecDigest,
	}, model.DrillStageTargetPreparation, model.OperationTargetPrepare, "prepare-target", 0)
	if err != nil {
		t.Fatalf("NewOperation() error = %v", err)
	}
	result.Status = model.DrillStatusFailed
	result.Failure = &model.DrillFailure{Stage: model.DrillStageTargetPreparation, Message: "executor lost"}
	result.Operations = []model.OperationCheckpoint{{
		SchemaVersion: model.CurrentOperationCheckpointSchemaVersion,
		Operation:     operation,
		State:         model.OperationStateIntent,
		StartedAt:     result.StartedAt,
		UpdatedAt:     result.StartedAt,
	}}
	err = (JSONFileSink{Path: filepath.Join(t.TempDir(), "report.json")}).Write(context.Background(), result)
	if err == nil || !strings.Contains(err.Error(), "non-terminal state") {
		t.Fatalf("Write(intent operation) error = %v", err)
	}
}

func TestJSONFileSinkRejectsMissingFailureBeforeCreatingDirectory(t *testing.T) {
	result := validTestResult()
	result.Status = model.DrillStatusFailed
	reportDir := filepath.Join(t.TempDir(), "reports")
	err := (JSONFileSink{Path: filepath.Join(reportDir, "drill.json")}).Write(context.Background(), result)
	if err == nil || !strings.Contains(err.Error(), "failed report requires failure details") {
		t.Fatalf("expected producer failure validation error, got %v", err)
	}
	if _, statErr := os.Stat(reportDir); !os.IsNotExist(statErr) {
		t.Fatalf("invalid report created output directory: %v", statErr)
	}
}

func TestReadJSONRejectsBrokenEvidenceReference(t *testing.T) {
	result := validTestResult()
	result.Checks = []model.Check{{
		Name:        "sql",
		Status:      model.CheckStatusPassed,
		EvidenceIDs: []string{"missing"},
	}}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	_, err = ReadJSON(strings.NewReader(string(data)))
	if err == nil || !strings.Contains(err.Error(), "references missing evidence") {
		t.Fatalf("expected broken reference error, got %v", err)
	}
}

func TestReadJSONRejectsPassedSQLWithFailedCommand(t *testing.T) {
	report, err := ReadJSONFile("../../examples/pitr-report.json")
	if err != nil {
		t.Fatalf("read legacy assertion control: %v", err)
	}
	changed := 0
	for _, record := range report.Evidence {
		if record.Source == string(model.ProbeSQL) && record.Command != nil {
			record.Command.ExitStatus = model.ExitStatus{Started: true, Exited: true, ExitCode: 3}
			changed++
		}
	}
	if changed != 1 {
		t.Fatalf("expected one SQL command, got %d", changed)
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadJSON(bytes.NewReader(data)); err == nil || !strings.Contains(err.Error(), "unsuccessful command") {
		t.Fatalf("ReadJSON() error = %v, want failed SQL command rejection", err)
	}
}

func TestBoolV1RequiresBothFormatMarkersAcrossReportRoundTrip(t *testing.T) {
	result := validTestResult()
	var proof *model.EvidenceRecord
	for i := range result.Checks {
		c := &result.Checks[i]
		if c.Probe != model.ProbeSQL {
			continue
		}
		c.Attributes["assertion"] = "boolean_true"
		c.Attributes["assertion_format"] = "bool-v1"
		for j := range result.Evidence {
			e := &result.Evidence[j]
			if len(c.EvidenceIDs) == 1 && c.EvidenceIDs[0] == e.ID {
				proof = e
			}
		}
	}
	if proof == nil {
		t.Fatal("missing SQL probe evidence")
	}
	proof.Source = "sql"
	proof.Kind = model.EvidenceCommand
	proof.Command = &model.CommandEvidence{
		Args: sqlproof.AssertionArgs("select true", model.RunningPostgres{ConnString: "[REDACTED]"}),
		Path: "psql", StartedAt: proof.CollectedAt, FinishedAt: proof.CollectedAt,
		ExitStatus:  model.ExitStatus{Started: true, Exited: true, Success: true},
		StdoutBytes: 5,
	}
	proof.Attributes["operation"] = "run"
	proof.Attributes["assertion_format"] = "bool-v1"
	proof.Attributes["stdout_policy"] = "assertion_value_not_retained"

	var b bytes.Buffer
	if err := WriteJSON(&b, result); err != nil {
		t.Fatal(err)
	}
	loaded, err := ReadJSON(&b)
	if err != nil {
		t.Fatal(err)
	}
	for i := range loaded.Evidence {
		if loaded.Evidence[i].ID == proof.ID {
			delete(loaded.Evidence[i].Attributes, "assertion_format")
		}
	}
	data, err := json.Marshal(loaded)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadJSON(bytes.NewReader(data)); err == nil || !strings.Contains(err.Error(), "inconsistent assertion format") {
		t.Fatalf("ReadJSON() error = %v, want inconsistent assertion format", err)
	}
}

// Frozen output of the v4 writer (97f2587). A latest recovery with a
// one-minute-old backup used to satisfy a five-minute RPO.
func TestV4BackupBoundRPOIsHistoricalOnly(t *testing.T) {
	r, err := ReadJSONFile("testdata/v4-backup-rpo.json")
	if err != nil {
		t.Fatal(err)
	}
	if r.SchemaVersion != model.ReportSchemaV4 || r.Status != model.DrillStatusPassed {
		t.Fatal("expected historical v4 pass")
	}
	r.SchemaVersion = model.CurrentReportSchemaVersion
	// Upgrade only the version proof so the test still reaches the RPO gate.
	setTestWALGVersion(&r)
	rejectWALGReport(t, r, "policy_evaluation does not match report facts")
}
