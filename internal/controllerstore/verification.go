package controllerstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

func verifyCurrentDatabase(ctx context.Context, database *sql.DB) error {
	return verifyCurrentDatabaseWith(ctx, database, verifyOptions{})
}

func verifyCurrentDatabaseWith(ctx context.Context, database *sql.DB, options verifyOptions) error {
	if _, err := validateConnectionSettings(ctx, database); err != nil {
		return err
	}
	tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := verifyControllerSnapshot(ctx, tx, options); err != nil {
		return err
	}
	return tx.Commit()
}

// Open, explicit verification, upgrades, and maintenance planning must validate
// the same protocol state. Callers keep this query set in one snapshot.
func verifyControllerSnapshot(ctx context.Context, queryer schemaQueryer, options verifyOptions) (_ metadata, returnErr error) {
	return verifyControllerSchemaSnapshot(ctx, queryer, currentSchema, options)
}

func verifyControllerSchemaSnapshot(ctx context.Context, queryer schemaQueryer, schema int, options verifyOptions) (_ metadata, returnErr error) {
	identity, err := readSchemaIdentity(ctx, queryer)
	if err != nil {
		return metadata{}, err
	}
	if identity.applicationID != applicationID || identity.version != schema || schema < oldestSchema || schema > currentSchema {
		return metadata{}, fmt.Errorf("%w: controller database identity changed", ErrWrongDatabase)
	}
	value, err := validateSchemaMetadata(ctx, queryer, identity.version)
	if err != nil {
		return metadata{}, err
	}
	if err := verifySQLiteIntegrity(ctx, queryer); err != nil {
		return metadata{}, err
	}
	foreignKeyErr := verifyForeignKeys(ctx, queryer)
	if foreignKeyErr != nil && !errors.Is(foreignKeyErr, ErrIntegrity) {
		return metadata{}, foreignKeyErr
	}
	// Preserve the typed domain diagnosis as well as SQLite's orphan check.
	defer func() { returnErr = errors.Join(returnErr, foreignKeyErr) }()
	if schema >= 2 {
		if err := verifyInventory(ctx, queryer, schema); err != nil {
			return metadata{}, err
		}
	}
	if schema >= 3 {
		if err := verifyAdmittedRuns(ctx, queryer, schema); err != nil {
			return metadata{}, err
		}
	}
	if schema >= 4 {
		if err := verifyAttempts(ctx, queryer, schema); err != nil {
			return metadata{}, err
		}
	}
	if schema >= 7 {
		if err := verifyAttemptClaimResolutions(ctx, queryer, schema); err != nil {
			return metadata{}, err
		}
	}
	if options.checkpoint != nil {
		options.checkpoint("after-attempts")
	}
	if schema >= 6 {
		if err := verifyAttemptHeartbeats(ctx, queryer, schema); err != nil {
			return metadata{}, err
		}
	}
	if schema >= 5 {
		if err := verifyReconciliation(ctx, queryer, schema); err != nil {
			return metadata{}, err
		}
	}
	if schema >= 9 {
		if err := verifyClaimStreams(ctx, queryer, schema); err != nil {
			return metadata{}, err
		}
	}
	if schema >= 11 {
		if err := verifyClaimOutcomeAcknowledgements(ctx, queryer, value); err != nil {
			return metadata{}, err
		}
	}
	if schema >= 12 {
		if err := verifyClaimRetirements(ctx, queryer, value); err != nil {
			return metadata{}, err
		}
	}
	return value, nil
}
