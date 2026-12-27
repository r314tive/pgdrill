package executor

import (
	"context"
	"fmt"
)

func verifyClaimOutcomeAcknowledgements(
	ctx context.Context,
	queryer schemaQueryer,
	metadata journalMetadata,
) error {
	rows, err := queryer.QueryContext(ctx, `
SELECT claim_id
FROM executor_claim_outcome_acknowledgements
ORDER BY prepared_at, claim_id
`)
	if err != nil {
		return err
	}
	var claimIDs []string
	for rows.Next() {
		if len(claimIDs) == maxRetainedAssignmentClaims {
			rows.Close() //nolint:errcheck
			return fmt.Errorf(
				"%w: executor journal exceeds %d claim outcome acknowledgements",
				ErrCorrupt,
				maxRetainedAssignmentClaims,
			)
		}
		var claimID string
		if err := rows.Scan(&claimID); err != nil {
			rows.Close() //nolint:errcheck
			return err
		}
		claimIDs = append(claimIDs, claimID)
	}
	if err := rows.Err(); err != nil {
		rows.Close() //nolint:errcheck
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, claimID := range claimIDs {
		row, found, err := loadClaimOutcomeAcknowledgementForSchema(ctx, queryer, claimID, metadata.schema)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: claim outcome acknowledgement disappeared", ErrCorrupt)
		}
		claim, found, err := loadAssignmentClaimByID(ctx, queryer, claimID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: claim outcome acknowledgement has no claim", ErrCorrupt)
		}
		expected, err := deriveClaimOutcomeAcknowledgement(ctx, queryer, claim)
		if err != nil {
			return fmt.Errorf("%w: derive claim outcome acknowledgement: %v", ErrCorrupt, err)
		}
		if row.Request != expected || row.PreparedAt.Before(metadata.createdAt) ||
			row.PreparedAt.Before(claim.resolvedAt) {
			return fmt.Errorf("%w: claim outcome acknowledgement disagrees with durable claim", ErrCorrupt)
		}
		if row.Receipt != nil && row.Receipt.Acknowledgement != expected {
			return fmt.Errorf("%w: claim outcome receipt disagrees with durable claim", ErrCorrupt)
		}
	}
	return nil
}
