// Package sqlproof checks the consistency of a SQL result with its retained
// command evidence. It does not reconstruct discarded query output.
package sqlproof

import (
	"fmt"
	"slices"
	"strings"

	"github.com/r314tive/pgdrill/internal/model"
)

const (
	PauseGuard                = " WHERE CASE WHEN pg_catalog.pg_is_in_recovery() THEN pg_catalog.pg_get_wal_replay_pause_state() = 'paused' ELSE false END"
	TimestampStartKey         = "assertion_start_key"
	BoolV1Result              = "16|t\n"
	FormatAttribute           = "assertion_format"
	BoolV1                    = "bool-v1"
	AssertionAttribute        = "assertion"
	BooleanTrue               = "boolean_true"
	StdoutPolicyAttribute     = "stdout_policy"
	AssertionValueNotRetained = "assertion_value_not_retained"
)

// ValidatePassed checks one already resolved evidence reference. The caller
// validates the records and their ownership before applying these rules.
func ValidatePassed(check model.Check, record model.EvidenceRecord) error {
	if check.Probe != model.ProbeSQL || check.Status != model.CheckStatusPassed {
		return nil
	}
	if record.Kind == model.EvidenceCommand && (record.Command == nil || !record.Command.ExitStatus.Success) {
		return fmt.Errorf("passed SQL check %q references unsuccessful command %q", check.Name, record.ID)
	}

	checkFormat, hasCheckFormat := check.Attributes[FormatAttribute]
	commandFormat, hasCommandFormat := record.Attributes[FormatAttribute]
	if !hasCheckFormat && !hasCommandFormat {
		// Earlier reports can contain non-command probe evidence and do not
		// attest the SQL type. Never infer bool-v1 from a legacy assertion.
		return nil
	}
	if checkFormat != BoolV1 || commandFormat != BoolV1 || check.Attributes[AssertionAttribute] != BooleanTrue {
		return fmt.Errorf("passed SQL check %q has an unsupported or inconsistent assertion format", check.Name)
	}
	if len(check.EvidenceIDs) != 1 || check.EvidenceIDs[0] != record.ID || record.Kind != model.EvidenceCommand ||
		record.Source != string(model.ProbeSQL) || record.Attributes["operation"] != "run" {
		return fmt.Errorf("passed SQL check %q requires one SQL command", check.Name)
	}
	// Only compare a visible statement with the assertion protocol. The
	// timestamp operation key is verified separately against the launch.
	if _, guarded := record.Attributes[TimestampStartKey]; guarded {
		args := record.Command.Args
		if len(args) < 2 {
			return fmt.Errorf("SQL assertion %q lacks the timestamp query", check.Name)
		}
		statement := args[len(args)-1]
		if statement != "[REDACTED]" && !strings.HasSuffix(statement, assertionSuffix(true)) {
			return fmt.Errorf("SQL assertion %q contradicts the timestamp pause guard", check.Name)
		}
	}
	// The bool-v1 wire result is exactly "16|t\n". Keep only its length.
	if record.Attributes[StdoutPolicyAttribute] != AssertionValueNotRetained ||
		record.Command.Stdout != "" || record.Command.StdoutTruncated || record.Command.StdoutBytes != int64(len(BoolV1Result)) {
		return fmt.Errorf("passed SQL check %q has inconsistent bool-v1 output metadata", check.Name)
	}
	return nil
}

// ValidateCurrentPassed additionally requires the bool-v1 command envelope
// whenever a current SQL probe claims a boolean result. The body itself
// can be redacted. A smoke check makes no assertion about its result.
func ValidateCurrentPassed(target model.RestoreTargetType, check model.Check, record model.EvidenceRecord) error {
	if check.Probe != model.ProbeSQL || check.Status != model.CheckStatusPassed {
		return nil
	}
	if err := ValidatePassed(check, record); err != nil {
		return err
	}
	if check.Attributes[FormatAttribute] != BoolV1 {
		if check.Attributes[AssertionAttribute] != "" || record.Attributes[StdoutPolicyAttribute] == AssertionValueNotRetained || record.Attributes[TimestampStartKey] != "" {
			return fmt.Errorf("SQL check %q lacks typed assertion evidence", check.Name)
		}
		return nil
	}
	args := record.Command.Args
	if target == model.RestoreTargetKubernetes {
		args = podSQLArgs(args)
	}
	// The connection string and query body can be redacted. Compare all
	// other arguments to the live protocol.
	flags := assertionFlags()
	if len(args) != len(flags)+3 || !slices.Equal(args[:len(flags)], flags) || args[len(flags)] == "" || args[len(flags)+1] != "-c" {
		return fmt.Errorf("SQL assertion %q has inconsistent psql arguments", check.Name)
	}
	statement := args[len(args)-1]
	if statement == "[REDACTED]" {
		return nil
	}
	_, guarded := record.Attributes[TimestampStartKey]
	body, ok := strings.CutPrefix(statement, assertionPrefix)
	body, end := strings.CutSuffix(body, assertionSuffix(guarded))
	if !ok || !end || strings.TrimSpace(body) == "" {
		return fmt.Errorf("SQL assertion %q lacks the bool-v1 query wrapper", check.Name)
	}
	return nil
}

// podSQLArgs accepts the noninteractive, environment-free transport used
// by CNPG PodExecRunner for a SQL assertion. Never search arbitrary argv
// for a matching suffix or interpret a local command as kubectl.
func podSQLArgs(args []string) []string {
	for _, flag := range []string{"--kubeconfig", "--context", "-n"} {
		if len(args) >= 2 && args[0] == flag && args[1] != "" {
			args = args[2:]
		}
	}
	// exec POD -c postgres -- PSQL_BINARY
	if len(args) < 6 || args[0] != "exec" || args[1] == "" || args[2] != "-c" || args[3] != "postgres" || args[4] != "--" || args[5] == "" {
		return nil
	}
	return args[6:]
}

const assertionPrefix = "SELECT pg_catalog.pg_typeof(q.value)::pg_catalog.oid, q.* FROM (\n"

func assertionFlags() []string {
	return []string{"-X", "-q", "-A", "-t", "-F", "|", "-v", "ON_ERROR_STOP=1", "-d"}
}

// MarkerPrefix opts a generated assertion into a server identity check.
// The local port is allocated after the immutable probe profile is built.
const MarkerPrefix = "/* pgdrill.source-marker/v1 */ "

func AssertionArgs(query string, pg model.RunningPostgres) []string {
	if strings.HasPrefix(query, MarkerPrefix) {
		query += fmt.Sprintf(" AND pg_catalog.encode(pg_catalog.convert_to(pg_catalog.current_setting('data_directory'), 'UTF8'), 'hex') = '%x' AND pg_catalog.inet_server_port() = %d", pg.DataDirectory, pg.Port)
	}
	return append(assertionFlags(), pg.ConnString, "-c", AssertionQuery(query, pg.TimestampStartKey != ""))
}

// AssertionQuery accepts a trusted subquery with an optional final semicolon.
// PostgreSQL supplies the first column's type OID (16 for bool). Keep every
// column and up to two rows so extra NULLs still produce field or row
// separators. Only one true boolean can emit exactly "16|t\n" in this mode.
func AssertionQuery(query string, requirePause bool) string {
	body := strings.TrimSuffix(strings.TrimRight(query, " \t\n\r\v\f"), ";")
	return assertionPrefix + body + assertionSuffix(requirePause)
}

func assertionSuffix(requirePause bool) string {
	// Observe the replay state in the same statement as the data assertion.
	// CASE guards the recovery-only function if the target has promoted.
	guard := ""
	if requirePause {
		guard = PauseGuard
	}
	return "\n) AS q(value)" + guard + " LIMIT 2"
}
