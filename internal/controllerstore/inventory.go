package controllerstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/r314tive/pgdrill/internal/jsonutil"
)

const (
	maxInventoryResources    = 10_000
	maxInventoryPayloadBytes = 1 << 20
	maxInventoryTotalBytes   = 4 << 20
	maxInventoryReasonBytes  = 1024
	maxInventoryAuditLimit   = 1000
)

var (
	inventoryKindPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
	inventoryIDPattern   = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._:/-]{0,126}[A-Za-z0-9])?$`)

	// ErrInventoryConflict identifies an optimistic generation mismatch. The
	// caller must reload the current inventory before retrying a replacement.
	ErrInventoryConflict = errors.New("controller inventory generation conflict")
	// ErrInventoryCorrupt identifies controller inventory whose immutable
	// revision, payload, head, generation, or audit invariants do not agree.
	ErrInventoryCorrupt = errors.New("controller inventory is corrupt")
)

// InventoryResourceInput is one active desired resource. ReplaceInventory
// tombstones every currently active resource omitted from the desired set.
type InventoryResourceInput struct {
	Kind    string
	ID      string
	Payload json.RawMessage
}

// InventoryHead is the current active revision or tombstone for one stable
// resource identity.
type InventoryHead struct {
	Kind              string
	ID                string
	Revision          string
	PriorRevision     string
	Deleted           bool
	Payload           json.RawMessage
	PayloadSHA256     string
	CreatedGeneration int64
	HeadGeneration    int64
	CreatedAt         time.Time
}

// InventorySnapshot is one committed inventory generation. Heads includes
// tombstones so callers can distinguish deletion from a never-seen identity.
type InventorySnapshot struct {
	Generation int64
	UpdatedAt  time.Time
	Heads      []InventoryHead
}

// InventoryAuditEvent is the bounded append-only record for one generation.
type InventoryAuditEvent struct {
	Generation    int64
	EventID       string
	ActorID       string
	Reason        string
	OccurredAt    time.Time
	Changes       json.RawMessage
	ChangesSHA256 string
}

type canonicalInventoryInput struct {
	kind          string
	id            string
	payload       []byte
	payloadDigest string
}

type inventoryOptions struct {
	now   func() time.Time
	fault func(string)
}

type inventoryAuditChange struct {
	Kind           string `json:"kind"`
	ID             string `json:"id"`
	BeforeRevision string `json:"before_revision,omitempty"`
	AfterRevision  string `json:"after_revision"`
	Deleted        bool   `json:"deleted"`
}

type inventoryRevisionEnvelope struct {
	Kind          string          `json:"kind"`
	ID            string          `json:"id"`
	PriorRevision string          `json:"prior_revision,omitempty"`
	Deleted       bool            `json:"deleted"`
	Payload       json.RawMessage `json:"payload,omitempty"`
}

type inventoryEventEnvelope struct {
	DatabaseID    string `json:"database_id"`
	Generation    int64  `json:"generation"`
	ActorID       string `json:"actor_id"`
	Reason        string `json:"reason"`
	OccurredAt    string `json:"occurred_at"`
	ChangesSHA256 string `json:"changes_sha256"`
}

// PrepareInventoryResource validates and canonicalizes one active resource and
// computes the immutable revision that would follow priorRevision. Callers use
// this to validate a complete prospective inventory before the generation CAS.
func PrepareInventoryResource(
	kind string,
	id string,
	priorRevision string,
	payload json.RawMessage,
) (InventoryResourceInput, string, error) {
	if !inventoryKindPattern.MatchString(kind) {
		return InventoryResourceInput{}, "", fmt.Errorf("invalid inventory resource kind %q", kind)
	}
	if err := validateInventoryID("inventory resource id", id); err != nil {
		return InventoryResourceInput{}, "", err
	}
	if priorRevision != "" && !validInventoryRevision(priorRevision) {
		return InventoryResourceInput{}, "", fmt.Errorf("invalid prior inventory revision")
	}
	canonical, _, err := canonicalInventoryPayload(payload)
	if err != nil {
		return InventoryResourceInput{}, "", err
	}
	revision, err := inventoryRevision(kind, id, priorRevision, false, canonical)
	if err != nil {
		return InventoryResourceInput{}, "", err
	}
	return InventoryResourceInput{
		Kind:    kind,
		ID:      id,
		Payload: append(json.RawMessage(nil), canonical...),
	}, revision, nil
}

// Inventory returns the complete current head set, including tombstones.
func (s *Store) Inventory(ctx context.Context) (InventorySnapshot, error) {
	if ctx == nil {
		return InventorySnapshot{}, fmt.Errorf("controller inventory context is required")
	}
	var snapshot InventorySnapshot
	err := s.withDatabase(func(database *sql.DB) error {
		var err error
		snapshot, err = loadInventorySnapshot(ctx, database)
		return err
	})
	if err != nil {
		return InventorySnapshot{}, fmt.Errorf("read controller inventory: %w", err)
	}
	return snapshot, nil
}

// ReplaceInventory atomically replaces the active desired resource set when
// expectedGeneration matches. Immutable revisions, tombstones, the new head
// set, the generation counter, and its audit event commit together.
func (s *Store) ReplaceInventory(
	ctx context.Context,
	expectedGeneration int64,
	actorID string,
	reason string,
	desired []InventoryResourceInput,
) (InventorySnapshot, error) {
	return s.replaceInventory(ctx, expectedGeneration, actorID, reason, desired, time.Now)
}

func (s *Store) replaceInventory(
	ctx context.Context,
	expectedGeneration int64,
	actorID string,
	reason string,
	desired []InventoryResourceInput,
	now func() time.Time,
) (InventorySnapshot, error) {
	return s.replaceInventoryWithOptions(
		ctx,
		expectedGeneration,
		actorID,
		reason,
		desired,
		inventoryOptions{now: now},
	)
}

func (s *Store) replaceInventoryWithOptions(
	ctx context.Context,
	expectedGeneration int64,
	actorID string,
	reason string,
	desired []InventoryResourceInput,
	options inventoryOptions,
) (InventorySnapshot, error) {
	if ctx == nil {
		return InventorySnapshot{}, fmt.Errorf("controller inventory context is required")
	}
	if err := ctx.Err(); err != nil {
		return InventorySnapshot{}, err
	}
	if expectedGeneration < 0 {
		return InventorySnapshot{}, fmt.Errorf("expected inventory generation must not be negative")
	}
	if options.now == nil {
		return InventorySnapshot{}, fmt.Errorf("controller inventory clock is required")
	}
	if err := validateInventoryID("actor_id", actorID); err != nil {
		return InventorySnapshot{}, err
	}
	if err := validateInventoryText("reason", reason, maxInventoryReasonBytes); err != nil {
		return InventorySnapshot{}, err
	}
	canonicalDesired, err := canonicalizeInventoryInputs(desired)
	if err != nil {
		return InventorySnapshot{}, err
	}
	occurredAt := options.now().UTC()
	if occurredAt.IsZero() {
		return InventorySnapshot{}, fmt.Errorf("controller inventory event time is required")
	}
	occurredAtRaw := occurredAt.Format(time.RFC3339Nano)

	var result InventorySnapshot
	err = s.withDatabase(func(database *sql.DB) error {
		tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck

		current, err := loadInventorySnapshot(ctx, tx)
		if err != nil {
			return err
		}
		metadata, err := validateSchemaMetadata(ctx, tx, currentSchema)
		if err != nil {
			return err
		}
		if current.Generation != expectedGeneration {
			return fmt.Errorf(
				"%w: expected %d, current %d",
				ErrInventoryConflict,
				expectedGeneration,
				current.Generation,
			)
		}
		if occurredAt.Before(metadata.createdAt) {
			return fmt.Errorf("controller inventory event time precedes database creation")
		}
		if current.Generation > 0 && occurredAt.Before(current.UpdatedAt) {
			return fmt.Errorf("controller inventory event time precedes current generation")
		}
		if current.Generation == math.MaxInt64 {
			return fmt.Errorf("controller inventory generation is exhausted")
		}
		nextGeneration := current.Generation + 1

		currentByKey := make(map[string]InventoryHead, len(current.Heads))
		for _, head := range current.Heads {
			currentByKey[inventoryKey(head.Kind, head.ID)] = head
		}
		desiredByKey := make(map[string]canonicalInventoryInput, len(canonicalDesired))
		for _, input := range canonicalDesired {
			desiredByKey[inventoryKey(input.kind, input.id)] = input
		}
		if err := requireInventoryIdentityLimit(currentByKey, desiredByKey, maxInventoryResources); err != nil {
			return err
		}

		changes := make([]inventoryAuditChange, 0, len(current.Heads)+len(canonicalDesired))
		nextHeads := make([]InventoryHead, 0, len(current.Heads)+len(canonicalDesired))
		for _, input := range canonicalDesired {
			key := inventoryKey(input.kind, input.id)
			currentHead, exists := currentByKey[key]
			if exists && !currentHead.Deleted &&
				currentHead.PayloadSHA256 == input.payloadDigest &&
				bytes.Equal(currentHead.Payload, input.payload) {
				nextHeads = append(nextHeads, currentHead)
				continue
			}
			prior := ""
			if exists {
				prior = currentHead.Revision
			}
			revision, err := inventoryRevision(input.kind, input.id, prior, false, input.payload)
			if err != nil {
				return err
			}
			next := InventoryHead{
				Kind:              input.kind,
				ID:                input.id,
				Revision:          revision,
				PriorRevision:     prior,
				Payload:           append(json.RawMessage(nil), input.payload...),
				PayloadSHA256:     input.payloadDigest,
				CreatedGeneration: nextGeneration,
				HeadGeneration:    nextGeneration,
				CreatedAt:         occurredAt,
			}
			nextHeads = append(nextHeads, next)
			changes = append(changes, inventoryAuditChange{
				Kind:           input.kind,
				ID:             input.id,
				BeforeRevision: prior,
				AfterRevision:  revision,
			})
		}
		for _, currentHead := range current.Heads {
			key := inventoryKey(currentHead.Kind, currentHead.ID)
			if _, desiredNow := desiredByKey[key]; desiredNow {
				continue
			}
			if currentHead.Deleted {
				nextHeads = append(nextHeads, currentHead)
				continue
			}
			revision, err := inventoryRevision(
				currentHead.Kind,
				currentHead.ID,
				currentHead.Revision,
				true,
				nil,
			)
			if err != nil {
				return err
			}
			next := InventoryHead{
				Kind:              currentHead.Kind,
				ID:                currentHead.ID,
				Revision:          revision,
				PriorRevision:     currentHead.Revision,
				Deleted:           true,
				CreatedGeneration: nextGeneration,
				HeadGeneration:    nextGeneration,
				CreatedAt:         occurredAt,
			}
			nextHeads = append(nextHeads, next)
			changes = append(changes, inventoryAuditChange{
				Kind:           currentHead.Kind,
				ID:             currentHead.ID,
				BeforeRevision: currentHead.Revision,
				AfterRevision:  revision,
				Deleted:        true,
			})
		}
		if len(changes) == 0 {
			result = current
			return nil
		}
		sortInventoryHeads(nextHeads)
		sort.Slice(changes, func(i, j int) bool {
			if changes[i].Kind != changes[j].Kind {
				return changes[i].Kind < changes[j].Kind
			}
			return changes[i].ID < changes[j].ID
		})

		changesPayload, err := json.Marshal(changes)
		if err != nil {
			return fmt.Errorf("encode controller inventory audit changes: %w", err)
		}
		changesDigest := sha256Hex(changesPayload)
		eventPayload, err := json.Marshal(inventoryEventEnvelope{
			DatabaseID:    metadata.databaseID,
			Generation:    nextGeneration,
			ActorID:       actorID,
			Reason:        reason,
			OccurredAt:    occurredAtRaw,
			ChangesSHA256: changesDigest,
		})
		if err != nil {
			return err
		}
		eventID := sha256Hex(eventPayload)
		if _, err := tx.ExecContext(ctx, `
INSERT INTO controller_inventory_audit (
    generation,
    event_id,
    actor_id,
    reason,
    occurred_at,
    changes,
    changes_sha256
) VALUES (?, ?, ?, ?, ?, ?, ?)
`, nextGeneration, eventID, actorID, reason, occurredAtRaw, changesPayload, changesDigest); err != nil {
			return err
		}
		for _, head := range nextHeads {
			if head.HeadGeneration != nextGeneration {
				continue
			}
			var payload any
			var payloadDigest any
			if !head.Deleted {
				payload = []byte(head.Payload)
				payloadDigest = head.PayloadSHA256
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO controller_inventory_revisions (
    kind,
    resource_id,
    revision,
    prior_revision,
    deleted,
    payload,
    payload_sha256,
    created_generation,
    created_at
) VALUES (?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?)
`, head.Kind, head.ID, head.Revision, head.PriorRevision, head.Deleted,
				payload, payloadDigest, nextGeneration, occurredAtRaw); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO controller_inventory_heads (kind, resource_id, revision, generation)
VALUES (?, ?, ?, ?)
ON CONFLICT (kind, resource_id) DO UPDATE SET
    revision = excluded.revision,
    generation = excluded.generation
`, head.Kind, head.ID, head.Revision, nextGeneration); err != nil {
				return err
			}
		}
		updated, err := tx.ExecContext(ctx, `
UPDATE controller_inventory_state
SET generation = ?, updated_at = ?
WHERE singleton = 1 AND generation = ?
`, nextGeneration, occurredAtRaw, expectedGeneration)
		if err != nil {
			return err
		}
		rows, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if rows != 1 {
			return fmt.Errorf("%w: generation changed during replacement", ErrInventoryConflict)
		}
		if options.fault != nil {
			options.fault("before-commit")
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if options.fault != nil {
			options.fault("after-commit")
		}
		result = InventorySnapshot{
			Generation: nextGeneration,
			UpdatedAt:  occurredAt,
			Heads:      nextHeads,
		}
		return nil
	})
	if err != nil {
		return InventorySnapshot{}, fmt.Errorf("replace controller inventory: %w", err)
	}
	return result, nil
}

// InventoryAudit returns append-only inventory events after one generation.
func (s *Store) InventoryAudit(
	ctx context.Context,
	afterGeneration int64,
	limit int,
) ([]InventoryAuditEvent, error) {
	if ctx == nil {
		return nil, fmt.Errorf("controller inventory context is required")
	}
	if afterGeneration < 0 {
		return nil, fmt.Errorf("inventory audit generation must not be negative")
	}
	if limit < 1 || limit > maxInventoryAuditLimit {
		return nil, fmt.Errorf("inventory audit limit must be between 1 and %d", maxInventoryAuditLimit)
	}
	var events []InventoryAuditEvent
	err := s.withDatabase(func(database *sql.DB) error {
		metadata, err := validateSchemaMetadata(ctx, database, currentSchema)
		if err != nil {
			return err
		}
		rows, err := database.QueryContext(ctx, `
SELECT generation, event_id, actor_id, reason, occurred_at, changes, changes_sha256
FROM controller_inventory_audit
WHERE generation > ?
ORDER BY generation
LIMIT ?
`, afterGeneration, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			event, err := scanInventoryAuditEvent(rows)
			if err != nil {
				return err
			}
			if err := validateInventoryAuditEvent(metadata.databaseID, event); err != nil {
				return err
			}
			events = append(events, event)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("read controller inventory audit: %w", err)
	}
	return events, nil
}

func canonicalizeInventoryInputs(inputs []InventoryResourceInput) ([]canonicalInventoryInput, error) {
	if len(inputs) > maxInventoryResources {
		return nil, fmt.Errorf("controller inventory exceeds %d resources", maxInventoryResources)
	}
	result := make([]canonicalInventoryInput, 0, len(inputs))
	seen := make(map[string]struct{}, len(inputs))
	totalBytes := 0
	for index, input := range inputs {
		if !inventoryKindPattern.MatchString(input.Kind) {
			return nil, fmt.Errorf("inventory resource %d has invalid kind %q", index, input.Kind)
		}
		if err := validateInventoryID(fmt.Sprintf("inventory resource %d id", index), input.ID); err != nil {
			return nil, err
		}
		key := inventoryKey(input.Kind, input.ID)
		if _, duplicate := seen[key]; duplicate {
			return nil, fmt.Errorf("duplicate inventory resource %s/%s", input.Kind, input.ID)
		}
		seen[key] = struct{}{}
		payload, digest, err := canonicalInventoryPayload(input.Payload)
		if err != nil {
			return nil, fmt.Errorf("inventory resource %s/%s: %w", input.Kind, input.ID, err)
		}
		totalBytes += len(payload)
		if totalBytes > maxInventoryTotalBytes {
			return nil, fmt.Errorf("controller inventory payloads exceed %d bytes", maxInventoryTotalBytes)
		}
		result = append(result, canonicalInventoryInput{
			kind:          input.Kind,
			id:            input.ID,
			payload:       payload,
			payloadDigest: digest,
		})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].kind != result[j].kind {
			return result[i].kind < result[j].kind
		}
		return result[i].id < result[j].id
	})
	return result, nil
}

func canonicalInventoryPayload(payload []byte) ([]byte, string, error) {
	if len(payload) == 0 {
		return nil, "", fmt.Errorf("payload is required")
	}
	if len(payload) > maxInventoryPayloadBytes {
		return nil, "", fmt.Errorf("payload exceeds %d bytes", maxInventoryPayloadBytes)
	}
	var value any
	if err := jsonutil.DecodeOne(payload, &value); err != nil {
		return nil, "", fmt.Errorf("parse payload: %w", err)
	}
	object, ok := value.(map[string]any)
	if !ok || object == nil {
		return nil, "", fmt.Errorf("payload must be a JSON object")
	}
	canonical, err := json.Marshal(object)
	if err != nil {
		return nil, "", fmt.Errorf("encode canonical payload: %w", err)
	}
	if len(canonical) > maxInventoryPayloadBytes {
		return nil, "", fmt.Errorf("canonical payload exceeds %d bytes", maxInventoryPayloadBytes)
	}
	return canonical, sha256Hex(canonical), nil
}

func inventoryRevision(
	kind string,
	id string,
	priorRevision string,
	deleted bool,
	payload []byte,
) (string, error) {
	envelope := inventoryRevisionEnvelope{
		Kind:          kind,
		ID:            id,
		PriorRevision: priorRevision,
		Deleted:       deleted,
	}
	if !deleted {
		envelope.Payload = payload
	}
	encoded, err := json.Marshal(envelope)
	if err != nil {
		return "", fmt.Errorf("encode controller inventory revision: %w", err)
	}
	return "sha256:" + sha256Hex(encoded), nil
}

func loadInventorySnapshot(ctx context.Context, queryer schemaQueryer) (InventorySnapshot, error) {
	var generation int64
	var updatedAt sql.NullString
	if err := queryer.QueryRowContext(ctx, `
SELECT generation, updated_at
FROM controller_inventory_state
WHERE singleton = 1
`).Scan(&generation, &updatedAt); err != nil {
		return InventorySnapshot{}, fmt.Errorf("read controller inventory generation: %w", err)
	}
	snapshot := InventorySnapshot{Generation: generation}
	if generation == 0 {
		if updatedAt.Valid {
			return InventorySnapshot{}, fmt.Errorf("%w: empty generation has an update time", ErrInventoryCorrupt)
		}
	} else {
		if !updatedAt.Valid {
			return InventorySnapshot{}, fmt.Errorf("%w: committed generation has no update time", ErrInventoryCorrupt)
		}
		parsed, err := parseCanonicalTime(updatedAt.String)
		if err != nil {
			return InventorySnapshot{}, fmt.Errorf("%w: invalid inventory update time: %v", ErrInventoryCorrupt, err)
		}
		snapshot.UpdatedAt = parsed
	}

	rows, err := queryer.QueryContext(ctx, `
SELECT
    h.kind,
    h.resource_id,
    h.revision,
    h.generation,
    r.prior_revision,
    r.deleted,
    r.payload,
    r.payload_sha256,
    r.created_generation,
    r.created_at
FROM controller_inventory_heads AS h
JOIN controller_inventory_revisions AS r
  ON r.kind = h.kind
 AND r.resource_id = h.resource_id
 AND r.revision = h.revision
ORDER BY h.kind, h.resource_id
`)
	if err != nil {
		return InventorySnapshot{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var head InventoryHead
		var prior, payloadDigest sql.NullString
		var payload []byte
		var deleted int
		var createdAt string
		if err := rows.Scan(
			&head.Kind,
			&head.ID,
			&head.Revision,
			&head.HeadGeneration,
			&prior,
			&deleted,
			&payload,
			&payloadDigest,
			&head.CreatedGeneration,
			&createdAt,
		); err != nil {
			return InventorySnapshot{}, err
		}
		head.PriorRevision = prior.String
		head.Deleted = deleted == 1
		head.Payload = append(json.RawMessage(nil), payload...)
		head.PayloadSHA256 = payloadDigest.String
		parsed, err := parseCanonicalTime(createdAt)
		if err != nil {
			return InventorySnapshot{}, fmt.Errorf("%w: invalid revision time: %v", ErrInventoryCorrupt, err)
		}
		head.CreatedAt = parsed
		if err := validateInventoryHead(head, generation); err != nil {
			return InventorySnapshot{}, err
		}
		snapshot.Heads = append(snapshot.Heads, head)
	}
	if err := rows.Err(); err != nil {
		return InventorySnapshot{}, err
	}
	if generation == 0 && len(snapshot.Heads) != 0 {
		return InventorySnapshot{}, fmt.Errorf("%w: generation zero has resource heads", ErrInventoryCorrupt)
	}
	if len(snapshot.Heads) > maxInventoryResources {
		return InventorySnapshot{}, fmt.Errorf(
			"%w: inventory exceeds %d retained resource identities",
			ErrInventoryCorrupt,
			maxInventoryResources,
		)
	}
	var headCount int
	if err := queryer.QueryRowContext(ctx, `SELECT count(*) FROM controller_inventory_heads`).Scan(&headCount); err != nil {
		return InventorySnapshot{}, err
	}
	if headCount != len(snapshot.Heads) {
		return InventorySnapshot{}, fmt.Errorf("%w: inventory head references a missing revision", ErrInventoryCorrupt)
	}
	var nonLatestHeads int
	if err := queryer.QueryRowContext(ctx, `
SELECT count(*)
FROM (
    SELECT kind, resource_id, max(created_generation) AS latest_generation
    FROM controller_inventory_revisions
    GROUP BY kind, resource_id
) AS latest
LEFT JOIN controller_inventory_heads AS h
  ON h.kind = latest.kind
 AND h.resource_id = latest.resource_id
WHERE h.kind IS NULL OR h.generation != latest.latest_generation
`).Scan(&nonLatestHeads); err != nil {
		return InventorySnapshot{}, err
	}
	if nonLatestHeads != 0 {
		return InventorySnapshot{}, fmt.Errorf("%w: inventory head is not the latest resource revision", ErrInventoryCorrupt)
	}
	var auditCount, maximumAuditGeneration int64
	if err := queryer.QueryRowContext(ctx, `
SELECT count(*), coalesce(max(generation), 0)
FROM controller_inventory_audit
`).Scan(&auditCount, &maximumAuditGeneration); err != nil {
		return InventorySnapshot{}, err
	}
	if auditCount != generation || maximumAuditGeneration != generation {
		return InventorySnapshot{}, fmt.Errorf("%w: inventory audit generations do not match state", ErrInventoryCorrupt)
	}
	if generation > 0 {
		var latestAuditTime string
		if err := queryer.QueryRowContext(ctx, `
SELECT occurred_at
FROM controller_inventory_audit
WHERE generation = ?
`, generation).Scan(&latestAuditTime); err != nil {
			return InventorySnapshot{}, fmt.Errorf("%w: latest inventory audit event is missing", ErrInventoryCorrupt)
		}
		parsed, err := parseCanonicalTime(latestAuditTime)
		if err != nil || !parsed.Equal(snapshot.UpdatedAt) {
			return InventorySnapshot{}, fmt.Errorf("%w: latest audit time does not match inventory state", ErrInventoryCorrupt)
		}
	}
	return snapshot, nil
}

func validateInventoryHead(head InventoryHead, currentGeneration int64) error {
	if !inventoryKindPattern.MatchString(head.Kind) || !inventoryIDPattern.MatchString(head.ID) {
		return fmt.Errorf("%w: invalid resource identity", ErrInventoryCorrupt)
	}
	if head.CreatedGeneration < 1 || head.HeadGeneration != head.CreatedGeneration ||
		head.HeadGeneration > currentGeneration {
		return fmt.Errorf("%w: invalid generation for %s/%s", ErrInventoryCorrupt, head.Kind, head.ID)
	}
	if head.Deleted {
		if len(head.Payload) != 0 || head.PayloadSHA256 != "" || head.PriorRevision == "" {
			return fmt.Errorf("%w: invalid tombstone for %s/%s", ErrInventoryCorrupt, head.Kind, head.ID)
		}
	} else {
		canonical, digest, err := canonicalInventoryPayload(head.Payload)
		if err != nil {
			return fmt.Errorf("%w: invalid payload for %s/%s: %v", ErrInventoryCorrupt, head.Kind, head.ID, err)
		}
		if !bytes.Equal(canonical, head.Payload) || digest != head.PayloadSHA256 {
			return fmt.Errorf("%w: non-canonical or mismatched payload for %s/%s", ErrInventoryCorrupt, head.Kind, head.ID)
		}
	}
	expected, err := inventoryRevision(
		head.Kind,
		head.ID,
		head.PriorRevision,
		head.Deleted,
		head.Payload,
	)
	if err != nil {
		return err
	}
	if expected != head.Revision {
		return fmt.Errorf("%w: revision mismatch for %s/%s", ErrInventoryCorrupt, head.Kind, head.ID)
	}
	return nil
}

func scanInventoryAuditEvent(scanner interface {
	Scan(...any) error
}) (InventoryAuditEvent, error) {
	var event InventoryAuditEvent
	var occurredAt string
	var changes []byte
	if err := scanner.Scan(
		&event.Generation,
		&event.EventID,
		&event.ActorID,
		&event.Reason,
		&occurredAt,
		&changes,
		&event.ChangesSHA256,
	); err != nil {
		return InventoryAuditEvent{}, err
	}
	parsed, err := parseCanonicalTime(occurredAt)
	if err != nil {
		return InventoryAuditEvent{}, fmt.Errorf("%w: invalid audit time: %v", ErrInventoryCorrupt, err)
	}
	event.OccurredAt = parsed
	event.Changes = append(json.RawMessage(nil), changes...)
	return event, nil
}

func validateInventoryAuditEvent(databaseID string, event InventoryAuditEvent) error {
	if event.Generation < 1 || !inventoryIDPattern.MatchString(event.ActorID) {
		return fmt.Errorf("%w: invalid inventory audit identity", ErrInventoryCorrupt)
	}
	if err := validateInventoryText("reason", event.Reason, maxInventoryReasonBytes); err != nil {
		return fmt.Errorf("%w: %v", ErrInventoryCorrupt, err)
	}
	changes, err := decodeInventoryAuditChanges(event.Changes)
	if err != nil {
		return fmt.Errorf("%w: invalid inventory audit changes", ErrInventoryCorrupt)
	}
	canonical, err := json.Marshal(changes)
	if err != nil || !bytes.Equal(canonical, event.Changes) {
		return fmt.Errorf("%w: non-canonical inventory audit changes", ErrInventoryCorrupt)
	}
	if sha256Hex(event.Changes) != event.ChangesSHA256 {
		return fmt.Errorf("%w: inventory audit change digest mismatch", ErrInventoryCorrupt)
	}
	payload, err := json.Marshal(inventoryEventEnvelope{
		DatabaseID:    databaseID,
		Generation:    event.Generation,
		ActorID:       event.ActorID,
		Reason:        event.Reason,
		OccurredAt:    event.OccurredAt.Format(time.RFC3339Nano),
		ChangesSHA256: event.ChangesSHA256,
	})
	if err != nil || sha256Hex(payload) != event.EventID {
		return fmt.Errorf("%w: inventory audit event identity mismatch", ErrInventoryCorrupt)
	}
	return nil
}

func decodeInventoryAuditChanges(payload []byte) ([]inventoryAuditChange, error) {
	var changes []inventoryAuditChange
	if err := jsonutil.DecodeOneStrict(payload, &changes); err != nil || len(changes) == 0 {
		return nil, fmt.Errorf("invalid audit changes")
	}
	for index, change := range changes {
		if !inventoryKindPattern.MatchString(change.Kind) || !inventoryIDPattern.MatchString(change.ID) ||
			!validInventoryRevision(change.AfterRevision) ||
			(change.BeforeRevision != "" && !validInventoryRevision(change.BeforeRevision)) {
			return nil, fmt.Errorf("invalid audit change at index %d", index)
		}
		if change.Deleted && change.BeforeRevision == "" {
			return nil, fmt.Errorf("tombstone audit change has no prior revision")
		}
		if index > 0 {
			previous := changes[index-1]
			if previous.Kind > change.Kind ||
				(previous.Kind == change.Kind && previous.ID >= change.ID) {
				return nil, fmt.Errorf("audit changes are not strictly ordered")
			}
		}
	}
	return changes, nil
}

func verifyInventory(ctx context.Context, queryer schemaQueryer, schemaVersion int) error {
	snapshot, err := loadInventorySnapshot(ctx, queryer)
	if err != nil {
		return err
	}
	metadata, err := validateSchemaMetadata(ctx, queryer, schemaVersion)
	if err != nil {
		return err
	}

	type expectedRevision struct {
		change     inventoryAuditChange
		generation int64
		occurredAt time.Time
	}
	expected := make(map[string]expectedRevision)
	rows, err := queryer.QueryContext(ctx, `
SELECT generation, event_id, actor_id, reason, occurred_at, changes, changes_sha256
FROM controller_inventory_audit
ORDER BY generation
`)
	if err != nil {
		return err
	}
	var eventCount int64
	var lastEventTime time.Time
	for rows.Next() {
		event, err := scanInventoryAuditEvent(rows)
		if err != nil {
			rows.Close() //nolint:errcheck
			return err
		}
		eventCount++
		if event.Generation != eventCount {
			rows.Close() //nolint:errcheck
			return fmt.Errorf("%w: inventory audit generations are not contiguous", ErrInventoryCorrupt)
		}
		if err := validateInventoryAuditEvent(metadata.databaseID, event); err != nil {
			rows.Close() //nolint:errcheck
			return err
		}
		if eventCount > 1 && event.OccurredAt.Before(lastEventTime) {
			rows.Close() //nolint:errcheck
			return fmt.Errorf("%w: inventory audit times are not monotonic", ErrInventoryCorrupt)
		}
		if event.OccurredAt.Before(metadata.createdAt) {
			rows.Close() //nolint:errcheck
			return fmt.Errorf("%w: inventory audit predates database creation", ErrInventoryCorrupt)
		}
		changes, err := decodeInventoryAuditChanges(event.Changes)
		if err != nil {
			rows.Close() //nolint:errcheck
			return fmt.Errorf("%w: %v", ErrInventoryCorrupt, err)
		}
		for _, change := range changes {
			key := inventoryKey(change.Kind, change.ID) + "\x00" + change.AfterRevision
			if _, duplicate := expected[key]; duplicate {
				rows.Close() //nolint:errcheck
				return fmt.Errorf("%w: duplicate audit revision", ErrInventoryCorrupt)
			}
			expected[key] = expectedRevision{
				change:     change,
				generation: event.Generation,
				occurredAt: event.OccurredAt,
			}
		}
		lastEventTime = event.OccurredAt
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if eventCount != snapshot.Generation {
		return fmt.Errorf(
			"%w: inventory generation %d has %d audit events",
			ErrInventoryCorrupt,
			snapshot.Generation,
			eventCount,
		)
	}
	if eventCount > 0 && !lastEventTime.Equal(snapshot.UpdatedAt) {
		return fmt.Errorf("%w: inventory state time does not match latest audit event", ErrInventoryCorrupt)
	}

	revisionRows, err := queryer.QueryContext(ctx, `
SELECT
    kind,
    resource_id,
    revision,
    prior_revision,
    deleted,
    payload,
    payload_sha256,
    created_generation,
    created_at
FROM controller_inventory_revisions
ORDER BY created_generation, kind, resource_id
`)
	if err != nil {
		return err
	}
	seen := make(map[string]struct{})
	latestByResource := make(map[string]InventoryHead)
	for revisionRows.Next() {
		var head InventoryHead
		var prior, payloadDigest sql.NullString
		var payload []byte
		var deleted int
		var createdAt string
		if err := revisionRows.Scan(
			&head.Kind,
			&head.ID,
			&head.Revision,
			&prior,
			&deleted,
			&payload,
			&payloadDigest,
			&head.CreatedGeneration,
			&createdAt,
		); err != nil {
			revisionRows.Close() //nolint:errcheck
			return err
		}
		head.PriorRevision = prior.String
		head.Deleted = deleted == 1
		head.Payload = append(json.RawMessage(nil), payload...)
		head.PayloadSHA256 = payloadDigest.String
		head.HeadGeneration = head.CreatedGeneration
		head.CreatedAt, err = parseCanonicalTime(createdAt)
		if err != nil {
			revisionRows.Close() //nolint:errcheck
			return fmt.Errorf("%w: invalid revision time", ErrInventoryCorrupt)
		}
		if err := validateInventoryHead(head, snapshot.Generation); err != nil {
			revisionRows.Close() //nolint:errcheck
			return err
		}
		resourceKey := inventoryKey(head.Kind, head.ID)
		previous, hasPrevious := latestByResource[resourceKey]
		if hasPrevious && head.PriorRevision != previous.Revision {
			revisionRows.Close() //nolint:errcheck
			return fmt.Errorf("%w: inventory revision chain is not linear", ErrInventoryCorrupt)
		}
		if !hasPrevious && head.PriorRevision != "" {
			revisionRows.Close() //nolint:errcheck
			return fmt.Errorf("%w: initial inventory revision has a predecessor", ErrInventoryCorrupt)
		}
		if head.PriorRevision != "" {
			priorKey := inventoryKey(head.Kind, head.ID) + "\x00" + head.PriorRevision
			if _, ok := seen[priorKey]; !ok {
				revisionRows.Close() //nolint:errcheck
				return fmt.Errorf("%w: inventory revision ancestry is broken", ErrInventoryCorrupt)
			}
		}
		key := inventoryKey(head.Kind, head.ID) + "\x00" + head.Revision
		entry, ok := expected[key]
		if !ok || entry.generation != head.CreatedGeneration ||
			entry.change.BeforeRevision != head.PriorRevision ||
			entry.change.Deleted != head.Deleted ||
			!entry.occurredAt.Equal(head.CreatedAt) {
			revisionRows.Close() //nolint:errcheck
			return fmt.Errorf("%w: revision does not match its audit event", ErrInventoryCorrupt)
		}
		seen[key] = struct{}{}
		latestByResource[resourceKey] = head
	}
	if err := revisionRows.Close(); err != nil {
		return err
	}
	if err := revisionRows.Err(); err != nil {
		return err
	}
	if len(seen) != len(expected) {
		return fmt.Errorf("%w: audit references a missing inventory revision", ErrInventoryCorrupt)
	}
	if len(latestByResource) != len(snapshot.Heads) {
		return fmt.Errorf("%w: inventory heads do not cover every resource revision chain", ErrInventoryCorrupt)
	}
	for _, head := range snapshot.Heads {
		latest, ok := latestByResource[inventoryKey(head.Kind, head.ID)]
		if !ok || head.Revision != latest.Revision || head.HeadGeneration != latest.CreatedGeneration {
			return fmt.Errorf("%w: inventory head is not the latest resource revision", ErrInventoryCorrupt)
		}
	}
	return nil
}

func requireInventoryIdentityLimit(
	current map[string]InventoryHead,
	desired map[string]canonicalInventoryInput,
	limit int,
) error {
	identities := len(current)
	for key := range desired {
		if _, exists := current[key]; !exists {
			identities++
		}
	}
	if identities > limit {
		return fmt.Errorf("controller inventory exceeds %d retained resource identities", limit)
	}
	return nil
}

func validateInventoryID(field, value string) error {
	if !inventoryIDPattern.MatchString(value) {
		return fmt.Errorf("%s %q is invalid", field, value)
	}
	return nil
}

func validateInventoryText(field, value string, maxBytes int) error {
	if !utf8.ValidString(value) {
		return fmt.Errorf("%s must be valid UTF-8", field)
	}
	if len(value) > maxBytes {
		return fmt.Errorf("%s exceeds %d bytes", field, maxBytes)
	}
	if strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return fmt.Errorf("%s must not contain control characters", field)
	}
	return nil
}

func inventoryKey(kind, id string) string {
	return kind + "\x00" + id
}

func validInventoryRevision(value string) bool {
	if len(value) != len("sha256:")+sha256.Size*2 || !strings.HasPrefix(value, "sha256:") {
		return false
	}
	digest := strings.TrimPrefix(value, "sha256:")
	decoded, err := hex.DecodeString(digest)
	return err == nil && len(decoded) == sha256.Size && digest == strings.ToLower(digest)
}

func sortInventoryHeads(heads []InventoryHead) {
	sort.Slice(heads, func(i, j int) bool {
		if heads[i].Kind != heads[j].Kind {
			return heads[i].Kind < heads[j].Kind
		}
		return heads[i].ID < heads[j].ID
	})
}

func sha256Hex(payload []byte) string {
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:])
}
