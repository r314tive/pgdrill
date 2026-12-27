package controllerstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

const (
	applicationID       = 0x50474452
	oldestSchema        = 1
	currentSchema       = 12
	migrationV1Name     = "bootstrap-controller-store"
	migrationV2Name     = "versioned-controller-inventory"
	migrationV3Name     = "immutable-run-admission"
	migrationV4Name     = "attempt-queue-and-leases"
	migrationV5Name     = "post-restore-reconciliation-gate"
	migrationV6Name     = "idempotent-attempt-heartbeats"
	migrationV7Name     = "authoritative-attempt-claim-resolution"
	migrationV8Name     = "restore-lineage-bound-assignment-claims"
	migrationV9Name     = "epoch-bound-executor-claim-stream-enrollment"
	migrationV10Name    = "sequenced-executor-claim-stream-enforcement"
	migrationV11Name    = "durable-claim-outcome-acknowledgement"
	migrationV12Name    = "digest-confirmed-claim-retirement-boundary"
	databaseIdentityLen = 16
)

var (
	// ErrWrongDatabase identifies a database without the expected controller
	// identity or canonical metadata.
	ErrWrongDatabase = errors.New("not a pgdrill controller database")
	// ErrUnsupportedSchema identifies a valid controller database whose schema
	// cannot be opened by this implementation.
	ErrUnsupportedSchema = errors.New("unsupported controller database schema")
	// ErrMigrationRequired identifies a supported older controller database
	// that must be upgraded with a verified pre-upgrade backup before Open.
	ErrMigrationRequired = errors.New("controller database migration required")
)

const migrationV1 = `
CREATE TABLE controller_metadata (
    singleton INTEGER NOT NULL PRIMARY KEY CHECK (singleton = 1),
    database_id TEXT NOT NULL
        CHECK (length(database_id) = 32)
        CHECK (database_id = lower(database_id))
        CHECK (database_id NOT GLOB '*[^0-9a-f]*'),
    schema_version INTEGER NOT NULL CHECK (schema_version > 0),
    created_at TEXT NOT NULL CHECK (length(created_at) > 0)
) STRICT;

CREATE TABLE controller_schema_migrations (
    version INTEGER NOT NULL PRIMARY KEY CHECK (version > 0),
    name TEXT NOT NULL UNIQUE CHECK (length(name) > 0),
    checksum TEXT NOT NULL
        CHECK (length(checksum) = 64)
        CHECK (checksum = lower(checksum))
        CHECK (checksum NOT GLOB '*[^0-9a-f]*'),
    applied_at TEXT NOT NULL CHECK (length(applied_at) > 0)
) STRICT;
`

const migrationV2 = `
CREATE TABLE controller_inventory_state (
    singleton INTEGER NOT NULL PRIMARY KEY CHECK (singleton = 1),
    generation INTEGER NOT NULL CHECK (generation >= 0),
    updated_at TEXT,
    CHECK (
        (generation = 0 AND updated_at IS NULL) OR
        (generation > 0 AND updated_at IS NOT NULL AND length(updated_at) > 0)
    )
) STRICT;

INSERT INTO controller_inventory_state (singleton, generation, updated_at)
VALUES (1, 0, NULL);

CREATE TABLE controller_inventory_audit (
    generation INTEGER NOT NULL PRIMARY KEY CHECK (generation > 0),
    event_id TEXT NOT NULL UNIQUE
        CHECK (length(event_id) = 64)
        CHECK (event_id = lower(event_id))
        CHECK (event_id NOT GLOB '*[^0-9a-f]*'),
    actor_id TEXT NOT NULL CHECK (length(actor_id) BETWEEN 1 AND 128),
    reason TEXT NOT NULL CHECK (length(reason) <= 1024),
    occurred_at TEXT NOT NULL CHECK (length(occurred_at) > 0),
    changes BLOB NOT NULL CHECK (length(changes) > 0),
    changes_sha256 TEXT NOT NULL
        CHECK (length(changes_sha256) = 64)
        CHECK (changes_sha256 = lower(changes_sha256))
        CHECK (changes_sha256 NOT GLOB '*[^0-9a-f]*')
) STRICT;

CREATE TABLE controller_inventory_revisions (
    kind TEXT NOT NULL CHECK (length(kind) BETWEEN 1 AND 64),
    resource_id TEXT NOT NULL CHECK (length(resource_id) BETWEEN 1 AND 128),
    revision TEXT NOT NULL
        CHECK (length(revision) = 71)
        CHECK (substr(revision, 1, 7) = 'sha256:')
        CHECK (substr(revision, 8) = lower(substr(revision, 8)))
        CHECK (substr(revision, 8) NOT GLOB '*[^0-9a-f]*'),
    prior_revision TEXT,
    deleted INTEGER NOT NULL CHECK (deleted IN (0, 1)),
    payload BLOB,
    payload_sha256 TEXT,
    created_generation INTEGER NOT NULL CHECK (created_generation > 0),
    created_at TEXT NOT NULL CHECK (length(created_at) > 0),
    PRIMARY KEY (kind, resource_id, revision),
    CHECK (
        (deleted = 0 AND payload IS NOT NULL AND length(payload) > 0 AND
            payload_sha256 IS NOT NULL AND length(payload_sha256) = 64 AND
            payload_sha256 = lower(payload_sha256) AND
            payload_sha256 NOT GLOB '*[^0-9a-f]*') OR
        (deleted = 1 AND payload IS NULL AND payload_sha256 IS NULL AND
            prior_revision IS NOT NULL)
    ),
    CHECK (
        prior_revision IS NULL OR
        (length(prior_revision) = 71 AND
            substr(prior_revision, 1, 7) = 'sha256:' AND
            substr(prior_revision, 8) = lower(substr(prior_revision, 8)) AND
            substr(prior_revision, 8) NOT GLOB '*[^0-9a-f]*')
    ),
    FOREIGN KEY (created_generation)
        REFERENCES controller_inventory_audit(generation)
        DEFERRABLE INITIALLY DEFERRED,
    FOREIGN KEY (kind, resource_id, prior_revision)
        REFERENCES controller_inventory_revisions(kind, resource_id, revision)
) STRICT;

CREATE TABLE controller_inventory_heads (
    kind TEXT NOT NULL,
    resource_id TEXT NOT NULL,
    revision TEXT NOT NULL,
    generation INTEGER NOT NULL CHECK (generation > 0),
    PRIMARY KEY (kind, resource_id),
    FOREIGN KEY (kind, resource_id, revision)
        REFERENCES controller_inventory_revisions(kind, resource_id, revision),
    FOREIGN KEY (generation)
        REFERENCES controller_inventory_audit(generation)
        DEFERRABLE INITIALLY DEFERRED
) STRICT;

CREATE INDEX controller_inventory_revisions_generation_idx
ON controller_inventory_revisions(created_generation, kind, resource_id);
`

const migrationV3 = `
CREATE TABLE controller_run_admission_state (
    singleton INTEGER NOT NULL PRIMARY KEY CHECK (singleton = 1),
    last_sequence INTEGER NOT NULL CHECK (last_sequence >= 0),
    last_admitted_at TEXT,
    CHECK (
        (last_sequence = 0 AND last_admitted_at IS NULL) OR
        (last_sequence > 0 AND last_admitted_at IS NOT NULL AND length(last_admitted_at) > 0)
    )
) STRICT;

INSERT INTO controller_run_admission_state (singleton, last_sequence, last_admitted_at)
VALUES (1, 0, NULL);

CREATE TABLE controller_admitted_runs (
    sequence INTEGER NOT NULL PRIMARY KEY CHECK (sequence > 0),
    event_id TEXT NOT NULL UNIQUE
        CHECK (length(event_id) = 64)
        CHECK (event_id = lower(event_id))
        CHECK (event_id NOT GLOB '*[^0-9a-f]*'),
    run_id TEXT NOT NULL UNIQUE CHECK (length(run_id) BETWEEN 1 AND 128),
    inventory_generation INTEGER NOT NULL CHECK (inventory_generation > 0),
    input_digest TEXT NOT NULL
        CHECK (length(input_digest) = 71)
        CHECK (substr(input_digest, 1, 7) = 'sha256:')
        CHECK (substr(input_digest, 8) = lower(substr(input_digest, 8)))
        CHECK (substr(input_digest, 8) NOT GLOB '*[^0-9a-f]*'),
    plan_digest TEXT NOT NULL
        CHECK (length(plan_digest) = 71)
        CHECK (substr(plan_digest, 1, 7) = 'sha256:')
        CHECK (substr(plan_digest, 8) = lower(substr(plan_digest, 8)))
        CHECK (substr(plan_digest, 8) NOT GLOB '*[^0-9a-f]*'),
    spec_digest TEXT NOT NULL
        CHECK (length(spec_digest) = 71)
        CHECK (substr(spec_digest, 1, 7) = 'sha256:')
        CHECK (substr(spec_digest, 8) = lower(substr(spec_digest, 8)))
        CHECK (substr(spec_digest, 8) NOT GLOB '*[^0-9a-f]*'),
    actor_id TEXT NOT NULL CHECK (length(actor_id) BETWEEN 1 AND 128),
    reason TEXT NOT NULL CHECK (length(reason) BETWEEN 1 AND 1024),
    admitted_at TEXT NOT NULL CHECK (length(admitted_at) > 0),
    payload BLOB NOT NULL CHECK (length(payload) > 0),
    payload_sha256 TEXT NOT NULL
        CHECK (length(payload_sha256) = 64)
        CHECK (payload_sha256 = lower(payload_sha256))
        CHECK (payload_sha256 NOT GLOB '*[^0-9a-f]*'),
    FOREIGN KEY (inventory_generation)
        REFERENCES controller_inventory_audit(generation)
) STRICT;

CREATE INDEX controller_admitted_runs_inventory_generation_idx
ON controller_admitted_runs(inventory_generation, sequence);
`

const migrationV4 = `
CREATE TABLE controller_attempt_state (
    singleton INTEGER NOT NULL PRIMARY KEY CHECK (singleton = 1),
    last_event_sequence INTEGER NOT NULL CHECK (last_event_sequence >= 0),
    last_event_at TEXT,
    last_fencing_token INTEGER NOT NULL CHECK (last_fencing_token >= 0),
    CHECK (
        (last_event_sequence = 0 AND last_event_at IS NULL) OR
        (last_event_sequence > 0 AND last_event_at IS NOT NULL AND length(last_event_at) > 0)
    )
) STRICT;

INSERT INTO controller_attempt_state (
    singleton,
    last_event_sequence,
    last_event_at,
    last_fencing_token
) VALUES (1, 0, NULL, 0);

CREATE TABLE controller_attempts (
    attempt_id TEXT NOT NULL PRIMARY KEY
        CHECK (length(attempt_id) = 32)
        CHECK (substr(attempt_id, 1, 8) = 'attempt-')
        CHECK (substr(attempt_id, 9) = lower(substr(attempt_id, 9)))
        CHECK (substr(attempt_id, 9) NOT GLOB '*[^0-9a-f]*'),
    run_id TEXT NOT NULL,
    attempt_number INTEGER NOT NULL CHECK (attempt_number > 0),
    mutation_scope TEXT NOT NULL CHECK (length(mutation_scope) BETWEEN 1 AND 512),
    actor_id TEXT NOT NULL CHECK (length(actor_id) BETWEEN 1 AND 128),
    reason TEXT NOT NULL CHECK (length(reason) BETWEEN 1 AND 1024),
    created_at TEXT NOT NULL CHECK (length(created_at) > 0),
    UNIQUE (run_id, attempt_number),
    FOREIGN KEY (run_id) REFERENCES controller_admitted_runs(run_id)
) STRICT;

CREATE TABLE controller_attempt_leases (
    claim_id TEXT NOT NULL PRIMARY KEY
        CHECK (length(claim_id) = 30)
        CHECK (substr(claim_id, 1, 6) = 'claim-')
        CHECK (substr(claim_id, 7) = lower(substr(claim_id, 7)))
        CHECK (substr(claim_id, 7) NOT GLOB '*[^0-9a-f]*'),
    lease_id TEXT NOT NULL UNIQUE
        CHECK (length(lease_id) = 64)
        CHECK (lease_id = lower(lease_id))
        CHECK (lease_id NOT GLOB '*[^0-9a-f]*'),
    attempt_id TEXT NOT NULL,
    lease_generation INTEGER NOT NULL CHECK (lease_generation > 0),
    fencing_token INTEGER NOT NULL UNIQUE CHECK (fencing_token > 0),
    holder_id TEXT NOT NULL CHECK (length(holder_id) BETWEEN 1 AND 128),
    issued_at TEXT NOT NULL CHECK (length(issued_at) > 0),
    initial_expires_at TEXT NOT NULL CHECK (length(initial_expires_at) > 0),
    UNIQUE (attempt_id, lease_generation),
    FOREIGN KEY (attempt_id) REFERENCES controller_attempts(attempt_id)
) STRICT;

CREATE TABLE controller_attempt_events (
    sequence INTEGER NOT NULL PRIMARY KEY CHECK (sequence > 0),
    event_id TEXT NOT NULL UNIQUE
        CHECK (length(event_id) = 64)
        CHECK (event_id = lower(event_id))
        CHECK (event_id NOT GLOB '*[^0-9a-f]*'),
    attempt_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN (
        'queued',
        'lease_acquired',
        'lease_renewed',
        'execution_started',
        'lease_released',
        'lease_expired',
        'reconciliation_completed',
        'terminal'
    )),
    state_after TEXT NOT NULL CHECK (state_after IN (
        'queued',
        'leased',
        'running',
        'reconciliation_required',
        'terminal'
    )),
    actor_id TEXT NOT NULL CHECK (length(actor_id) BETWEEN 1 AND 128),
    reason TEXT NOT NULL CHECK (length(reason) BETWEEN 1 AND 1024),
    occurred_at TEXT NOT NULL CHECK (length(occurred_at) > 0),
    claim_id TEXT,
    expires_at TEXT,
    reconciliation_digest TEXT,
    terminal_status TEXT CHECK (
        terminal_status IS NULL OR terminal_status IN ('passed', 'failed', 'aborted')
    ),
    report_digest TEXT,
    CHECK (
        reconciliation_digest IS NULL OR (
            length(reconciliation_digest) = 71 AND
            substr(reconciliation_digest, 1, 7) = 'sha256:' AND
            substr(reconciliation_digest, 8) = lower(substr(reconciliation_digest, 8)) AND
            substr(reconciliation_digest, 8) NOT GLOB '*[^0-9a-f]*'
        )
    ),
    CHECK (
        report_digest IS NULL OR (
            length(report_digest) = 71 AND
            substr(report_digest, 1, 7) = 'sha256:' AND
            substr(report_digest, 8) = lower(substr(report_digest, 8)) AND
            substr(report_digest, 8) NOT GLOB '*[^0-9a-f]*'
        )
    ),
    FOREIGN KEY (attempt_id) REFERENCES controller_attempts(attempt_id),
    FOREIGN KEY (claim_id) REFERENCES controller_attempt_leases(claim_id)
) STRICT;

CREATE INDEX controller_attempts_run_idx
ON controller_attempts(run_id, attempt_number);

CREATE INDEX controller_attempts_scope_idx
ON controller_attempts(mutation_scope, created_at, attempt_id);

CREATE INDEX controller_attempt_events_attempt_idx
ON controller_attempt_events(attempt_id, sequence);
`

const migrationV5 = `
CREATE TABLE controller_reconciliation_gates (
    generation INTEGER NOT NULL PRIMARY KEY CHECK (generation > 0),
    restore_id TEXT NOT NULL UNIQUE
        CHECK (length(restore_id) = 16)
        CHECK (restore_id = lower(restore_id))
        CHECK (restore_id NOT GLOB '*[^0-9a-f]*'),
    source_sha256 TEXT NOT NULL
        CHECK (length(source_sha256) = 71)
        CHECK (substr(source_sha256, 1, 7) = 'sha256:')
        CHECK (substr(source_sha256, 8) = lower(substr(source_sha256, 8)))
        CHECK (substr(source_sha256, 8) NOT GLOB '*[^0-9a-f]*'),
    created_at TEXT NOT NULL CHECK (length(created_at) > 0),
    completed_at TEXT
) STRICT;

CREATE TABLE controller_reconciliation_requirements (
    gate_generation INTEGER NOT NULL,
    requirement TEXT NOT NULL CHECK (requirement IN (
        'terminal_reports',
        'execution_state',
        'owned_resources'
    )),
    subject_digest TEXT,
    evidence_digest TEXT,
    actor_id TEXT,
    reason TEXT,
    completed_at TEXT,
    PRIMARY KEY (gate_generation, requirement),
    CHECK (
        (subject_digest IS NULL AND evidence_digest IS NULL AND actor_id IS NULL AND
            reason IS NULL AND completed_at IS NULL) OR
        (subject_digest IS NOT NULL AND length(subject_digest) = 71 AND
            substr(subject_digest, 1, 7) = 'sha256:' AND
            substr(subject_digest, 8) = lower(substr(subject_digest, 8)) AND
            substr(subject_digest, 8) NOT GLOB '*[^0-9a-f]*' AND
            evidence_digest IS NOT NULL AND length(evidence_digest) = 71 AND
            substr(evidence_digest, 1, 7) = 'sha256:' AND
            substr(evidence_digest, 8) = lower(substr(evidence_digest, 8)) AND
            substr(evidence_digest, 8) NOT GLOB '*[^0-9a-f]*' AND
            actor_id IS NOT NULL AND length(actor_id) BETWEEN 1 AND 128 AND
            reason IS NOT NULL AND length(reason) BETWEEN 1 AND 1024 AND
            completed_at IS NOT NULL AND length(completed_at) > 0)
    ),
    FOREIGN KEY (gate_generation)
        REFERENCES controller_reconciliation_gates(generation)
) STRICT;

CREATE TABLE controller_reconciliation_state (
    singleton INTEGER NOT NULL PRIMARY KEY CHECK (singleton = 1),
    current_generation INTEGER,
    CHECK (current_generation IS NULL OR current_generation > 0),
    FOREIGN KEY (current_generation)
        REFERENCES controller_reconciliation_gates(generation)
) STRICT;

INSERT INTO controller_reconciliation_state (singleton, current_generation)
VALUES (1, NULL);
`

const migrationV6 = `
CREATE TABLE controller_attempt_heartbeat_state (
    singleton INTEGER NOT NULL PRIMARY KEY CHECK (singleton = 1),
    required_after_event_sequence INTEGER NOT NULL CHECK (required_after_event_sequence >= 0),
    required_after_event_id TEXT,
    CHECK (
        (required_after_event_sequence = 0 AND required_after_event_id IS NULL) OR
        (required_after_event_sequence > 0 AND
            required_after_event_id IS NOT NULL AND
            length(required_after_event_id) = 64 AND
            required_after_event_id = lower(required_after_event_id) AND
            required_after_event_id NOT GLOB '*[^0-9a-f]*')
    )
) STRICT;

INSERT INTO controller_attempt_heartbeat_state (
    singleton,
    required_after_event_sequence,
    required_after_event_id
)
SELECT 1,
       state.last_event_sequence,
       CASE
           WHEN state.last_event_sequence = 0 THEN NULL
           ELSE events.event_id
       END
FROM controller_attempt_state AS state
LEFT JOIN controller_attempt_events AS events
  ON events.sequence = state.last_event_sequence
WHERE state.singleton = 1;

CREATE TABLE controller_attempt_heartbeats (
    heartbeat_id TEXT NOT NULL PRIMARY KEY
        CHECK (length(heartbeat_id) = 34)
        CHECK (substr(heartbeat_id, 1, 10) = 'heartbeat-')
        CHECK (substr(heartbeat_id, 11) = lower(substr(heartbeat_id, 11)))
        CHECK (substr(heartbeat_id, 11) NOT GLOB '*[^0-9a-f]*'),
    receipt_id TEXT NOT NULL UNIQUE
        CHECK (length(receipt_id) = 64)
        CHECK (receipt_id = lower(receipt_id))
        CHECK (receipt_id NOT GLOB '*[^0-9a-f]*'),
    claim_id TEXT NOT NULL,
    heartbeat_sequence INTEGER NOT NULL CHECK (heartbeat_sequence > 0),
    renewal_duration_ns INTEGER NOT NULL
        CHECK (renewal_duration_ns BETWEEN 1000000000 AND 3600000000000),
    observed_at TEXT NOT NULL CHECK (length(observed_at) > 0),
    previous_expires_at TEXT NOT NULL CHECK (length(previous_expires_at) > 0),
    renewed_expires_at TEXT NOT NULL CHECK (length(renewed_expires_at) > 0),
    event_sequence INTEGER NOT NULL UNIQUE CHECK (event_sequence > 0),
    UNIQUE (claim_id, heartbeat_sequence),
    FOREIGN KEY (claim_id) REFERENCES controller_attempt_leases(claim_id),
    FOREIGN KEY (event_sequence) REFERENCES controller_attempt_events(sequence)
) STRICT;
`

const migrationV7 = `
CREATE TABLE controller_attempt_claim_resolution_state (
    singleton INTEGER NOT NULL PRIMARY KEY CHECK (singleton = 1),
    last_sequence INTEGER NOT NULL CHECK (last_sequence >= 0),
    last_resolved_at TEXT,
    CHECK (
        (last_sequence = 0 AND last_resolved_at IS NULL) OR
        (last_sequence > 0 AND
            last_resolved_at IS NOT NULL AND length(last_resolved_at) > 0)
    )
) STRICT;

INSERT INTO controller_attempt_claim_resolution_state (
    singleton,
    last_sequence,
    last_resolved_at
) VALUES (1, 0, NULL);

CREATE TABLE controller_attempt_claim_resolutions (
    sequence INTEGER NOT NULL PRIMARY KEY CHECK (sequence > 0),
    resolution_id TEXT NOT NULL UNIQUE
        CHECK (length(resolution_id) = 64)
        CHECK (resolution_id = lower(resolution_id))
        CHECK (resolution_id NOT GLOB '*[^0-9a-f]*'),
    claim_id TEXT NOT NULL UNIQUE
        CHECK (length(claim_id) = 30)
        CHECK (substr(claim_id, 1, 6) = 'claim-')
        CHECK (substr(claim_id, 7) = lower(substr(claim_id, 7)))
        CHECK (substr(claim_id, 7) NOT GLOB '*[^0-9a-f]*'),
    holder_id TEXT NOT NULL CHECK (length(holder_id) BETWEEN 1 AND 128),
    lease_duration_ns INTEGER NOT NULL
        CHECK (lease_duration_ns BETWEEN 1000000000 AND 3600000000000),
    disposition TEXT NOT NULL CHECK (disposition IN ('unassigned', 'inactive')),
    attempt_id TEXT,
    lease_id TEXT,
    inactive_event_sequence INTEGER,
    resolved_at TEXT NOT NULL CHECK (length(resolved_at) > 0),
    CHECK (
        (disposition = 'unassigned' AND
            attempt_id IS NULL AND lease_id IS NULL AND
            inactive_event_sequence IS NULL) OR
        (disposition = 'inactive' AND
            attempt_id IS NOT NULL AND lease_id IS NOT NULL AND
            inactive_event_sequence IS NOT NULL AND
            inactive_event_sequence > 0)
    ),
    FOREIGN KEY (attempt_id) REFERENCES controller_attempts(attempt_id),
    FOREIGN KEY (lease_id) REFERENCES controller_attempt_leases(lease_id),
    FOREIGN KEY (inactive_event_sequence) REFERENCES controller_attempt_events(sequence)
) STRICT;

CREATE INDEX controller_attempt_claim_resolutions_disposition_idx
ON controller_attempt_claim_resolutions(disposition, sequence);
`

const migrationV8 = `
ALTER TABLE controller_attempt_claim_resolutions
ADD COLUMN claim_epoch TEXT
    CHECK (
        claim_epoch IS NULL OR (
            length(claim_epoch) = 64 AND
            claim_epoch = lower(claim_epoch) AND
            claim_epoch NOT GLOB '*[^0-9a-f]*'
        )
    );

ALTER TABLE controller_attempt_claim_resolutions
ADD COLUMN controller_epoch TEXT
    CHECK (
        (controller_epoch IS NULL AND claim_epoch IS NULL) OR (
            controller_epoch IS NOT NULL AND claim_epoch IS NOT NULL AND
            length(controller_epoch) = 64 AND
            controller_epoch = lower(controller_epoch) AND
            controller_epoch NOT GLOB '*[^0-9a-f]*'
        )
    );
`

const migrationV9 = `
CREATE TABLE controller_claim_stream_event_state (
    singleton INTEGER NOT NULL PRIMARY KEY CHECK (singleton = 1),
    last_sequence INTEGER NOT NULL CHECK (last_sequence >= 0),
    last_occurred_at TEXT,
    CHECK (
        (last_sequence = 0 AND last_occurred_at IS NULL) OR
        (last_sequence > 0 AND
            last_occurred_at IS NOT NULL AND length(last_occurred_at) > 0)
    )
) STRICT;

INSERT INTO controller_claim_stream_event_state (
    singleton,
    last_sequence,
    last_occurred_at
) VALUES (1, 0, NULL);

CREATE TABLE controller_claim_stream_events (
    sequence INTEGER NOT NULL PRIMARY KEY CHECK (sequence > 0),
    event_id TEXT NOT NULL UNIQUE
        CHECK (length(event_id) = 64)
        CHECK (event_id = lower(event_id))
        CHECK (event_id NOT GLOB '*[^0-9a-f]*'),
    stream_id TEXT NOT NULL
        CHECK (length(stream_id) = 32)
        CHECK (stream_id = lower(stream_id))
        CHECK (stream_id NOT GLOB '*[^0-9a-f]*'),
    executor_id TEXT NOT NULL CHECK (length(executor_id) BETWEEN 1 AND 128),
    assignment_epoch TEXT NOT NULL
        CHECK (length(assignment_epoch) = 64)
        CHECK (assignment_epoch = lower(assignment_epoch))
        CHECK (assignment_epoch NOT GLOB '*[^0-9a-f]*'),
    kind TEXT NOT NULL CHECK (kind IN ('enrolled', 'revoked')),
    actor_id TEXT NOT NULL CHECK (length(actor_id) BETWEEN 1 AND 128),
    reason TEXT NOT NULL CHECK (length(reason) BETWEEN 1 AND 1024),
    occurred_at TEXT NOT NULL CHECK (length(occurred_at) > 0),
    UNIQUE (stream_id, assignment_epoch, kind)
) STRICT;

CREATE TABLE controller_claim_streams (
    stream_id TEXT NOT NULL
        CHECK (length(stream_id) = 32)
        CHECK (stream_id = lower(stream_id))
        CHECK (stream_id NOT GLOB '*[^0-9a-f]*'),
    executor_id TEXT NOT NULL CHECK (length(executor_id) BETWEEN 1 AND 128),
    assignment_epoch TEXT NOT NULL
        CHECK (length(assignment_epoch) = 64)
        CHECK (assignment_epoch = lower(assignment_epoch))
        CHECK (assignment_epoch NOT GLOB '*[^0-9a-f]*'),
    status TEXT NOT NULL CHECK (status IN ('active', 'revoked')),
    enrolled_event_sequence INTEGER NOT NULL CHECK (enrolled_event_sequence > 0),
    revoked_event_sequence INTEGER,
    PRIMARY KEY (stream_id, assignment_epoch),
    CHECK (
        (status = 'active' AND revoked_event_sequence IS NULL) OR
        (status = 'revoked' AND revoked_event_sequence IS NOT NULL AND
            revoked_event_sequence > enrolled_event_sequence)
    ),
    FOREIGN KEY (enrolled_event_sequence)
        REFERENCES controller_claim_stream_events(sequence),
    FOREIGN KEY (revoked_event_sequence)
        REFERENCES controller_claim_stream_events(sequence)
) STRICT;

CREATE INDEX controller_claim_streams_executor_idx
ON controller_claim_streams(executor_id, assignment_epoch, status, stream_id);

CREATE INDEX controller_claim_stream_events_stream_idx
ON controller_claim_stream_events(stream_id, assignment_epoch, sequence);
`

const migrationV10 = `
ALTER TABLE controller_attempt_leases
ADD COLUMN claim_stream_id TEXT
    CHECK (
        claim_stream_id IS NULL OR (
            length(claim_stream_id) = 32 AND
            claim_stream_id = lower(claim_stream_id) AND
            claim_stream_id NOT GLOB '*[^0-9a-f]*'
        )
    );

ALTER TABLE controller_attempt_leases
ADD COLUMN claim_epoch TEXT
    CHECK (
        claim_epoch IS NULL OR (
            length(claim_epoch) = 64 AND
            claim_epoch = lower(claim_epoch) AND
            claim_epoch NOT GLOB '*[^0-9a-f]*'
        )
    );

ALTER TABLE controller_attempt_leases
ADD COLUMN claim_sequence INTEGER
    CHECK (
        (claim_sequence IS NULL AND claim_stream_id IS NULL AND claim_epoch IS NULL) OR
        (claim_sequence IS NOT NULL AND claim_sequence > 0 AND
            claim_stream_id IS NOT NULL AND claim_epoch IS NOT NULL)
    );

ALTER TABLE controller_attempt_claim_resolutions
ADD COLUMN claim_stream_id TEXT
    CHECK (
        claim_stream_id IS NULL OR (
            length(claim_stream_id) = 32 AND
            claim_stream_id = lower(claim_stream_id) AND
            claim_stream_id NOT GLOB '*[^0-9a-f]*'
        )
    );

ALTER TABLE controller_attempt_claim_resolutions
ADD COLUMN claim_sequence INTEGER
    CHECK (
        (claim_sequence IS NULL AND claim_stream_id IS NULL) OR
        (claim_sequence IS NOT NULL AND claim_sequence > 0 AND
            claim_stream_id IS NOT NULL AND claim_epoch IS NOT NULL)
    );

CREATE UNIQUE INDEX controller_attempt_leases_claim_stream_position_idx
ON controller_attempt_leases(claim_stream_id, claim_epoch, claim_sequence)
WHERE claim_stream_id IS NOT NULL;

CREATE UNIQUE INDEX controller_attempt_claim_resolutions_claim_stream_position_idx
ON controller_attempt_claim_resolutions(claim_stream_id, claim_epoch, claim_sequence)
WHERE claim_stream_id IS NOT NULL;

CREATE TABLE controller_claim_stream_positions (
    stream_id TEXT NOT NULL
        CHECK (length(stream_id) = 32)
        CHECK (stream_id = lower(stream_id))
        CHECK (stream_id NOT GLOB '*[^0-9a-f]*'),
    assignment_epoch TEXT NOT NULL
        CHECK (length(assignment_epoch) = 64)
        CHECK (assignment_epoch = lower(assignment_epoch))
        CHECK (assignment_epoch NOT GLOB '*[^0-9a-f]*'),
    baseline_sequence INTEGER NOT NULL CHECK (baseline_sequence > 0),
    last_sequence INTEGER NOT NULL CHECK (last_sequence >= baseline_sequence),
    last_claim_id TEXT NOT NULL
        CHECK (length(last_claim_id) = 30)
        CHECK (substr(last_claim_id, 1, 6) = 'claim-')
        CHECK (substr(last_claim_id, 7) = lower(substr(last_claim_id, 7)))
        CHECK (substr(last_claim_id, 7) NOT GLOB '*[^0-9a-f]*'),
    PRIMARY KEY (stream_id, assignment_epoch),
    FOREIGN KEY (stream_id, assignment_epoch)
        REFERENCES controller_claim_streams(stream_id, assignment_epoch)
) STRICT;
`

const migrationV11 = `
CREATE TABLE controller_claim_outcome_acknowledgements (
    acknowledgement_id TEXT NOT NULL PRIMARY KEY
        CHECK (length(acknowledgement_id) = 64)
        CHECK (acknowledgement_id = lower(acknowledgement_id))
        CHECK (acknowledgement_id NOT GLOB '*[^0-9a-f]*'),
    receipt_id TEXT NOT NULL UNIQUE
        CHECK (length(receipt_id) = 64)
        CHECK (receipt_id = lower(receipt_id))
        CHECK (receipt_id NOT GLOB '*[^0-9a-f]*'),
    stream_id TEXT NOT NULL
        CHECK (length(stream_id) = 32)
        CHECK (stream_id = lower(stream_id))
        CHECK (stream_id NOT GLOB '*[^0-9a-f]*'),
    assignment_epoch TEXT NOT NULL
        CHECK (length(assignment_epoch) = 64)
        CHECK (assignment_epoch = lower(assignment_epoch))
        CHECK (assignment_epoch NOT GLOB '*[^0-9a-f]*'),
    claim_sequence INTEGER NOT NULL CHECK (claim_sequence > 0),
    claim_id TEXT NOT NULL UNIQUE
        CHECK (length(claim_id) = 30)
        CHECK (substr(claim_id, 1, 6) = 'claim-')
        CHECK (substr(claim_id, 7) = lower(substr(claim_id, 7)))
        CHECK (substr(claim_id, 7) NOT GLOB '*[^0-9a-f]*'),
    holder_id TEXT NOT NULL CHECK (length(holder_id) BETWEEN 1 AND 128),
    outcome_kind TEXT NOT NULL CHECK (outcome_kind IN ('assignment', 'claim_resolution')),
    outcome_digest TEXT NOT NULL
        CHECK (length(outcome_digest) = 71)
        CHECK (substr(outcome_digest, 1, 7) = 'sha256:')
        CHECK (substr(outcome_digest, 8) = lower(substr(outcome_digest, 8)))
        CHECK (substr(outcome_digest, 8) NOT GLOB '*[^0-9a-f]*'),
    acknowledged_at TEXT NOT NULL CHECK (length(acknowledged_at) > 0),
    UNIQUE (stream_id, assignment_epoch, claim_sequence),
    FOREIGN KEY (stream_id, assignment_epoch)
        REFERENCES controller_claim_streams(stream_id, assignment_epoch)
) STRICT;

CREATE TABLE controller_claim_acknowledgement_positions (
    stream_id TEXT NOT NULL,
    assignment_epoch TEXT NOT NULL,
    baseline_sequence INTEGER NOT NULL CHECK (baseline_sequence > 0),
    acknowledged_through_sequence INTEGER NOT NULL CHECK (acknowledged_through_sequence >= 0),
    last_acknowledgement_id TEXT,
    advanced_at TEXT,
    latest_acknowledged_at TEXT,
    PRIMARY KEY (stream_id, assignment_epoch),
    CHECK (acknowledged_through_sequence >= baseline_sequence - 1),
    CHECK (latest_acknowledged_at IS NULL OR length(latest_acknowledged_at) > 0),
    CHECK (
        (acknowledged_through_sequence = baseline_sequence - 1 AND
            last_acknowledgement_id IS NULL AND advanced_at IS NULL) OR
        (acknowledged_through_sequence >= baseline_sequence AND
            last_acknowledgement_id IS NOT NULL AND
            length(last_acknowledgement_id) = 64 AND
            last_acknowledgement_id = lower(last_acknowledgement_id) AND
            last_acknowledgement_id NOT GLOB '*[^0-9a-f]*' AND
            advanced_at IS NOT NULL AND length(advanced_at) > 0)
    ),
    FOREIGN KEY (stream_id, assignment_epoch)
        REFERENCES controller_claim_stream_positions(stream_id, assignment_epoch),
    FOREIGN KEY (last_acknowledgement_id)
        REFERENCES controller_claim_outcome_acknowledgements(acknowledgement_id)
) STRICT;

INSERT INTO controller_claim_acknowledgement_positions (
    stream_id, assignment_epoch, baseline_sequence,
    acknowledged_through_sequence, last_acknowledgement_id, advanced_at,
    latest_acknowledged_at
)
SELECT stream_id, assignment_epoch, baseline_sequence,
       baseline_sequence - 1, NULL, NULL, NULL
FROM controller_claim_stream_positions;

CREATE INDEX controller_claim_outcome_acknowledgements_stream_idx
ON controller_claim_outcome_acknowledgements(
    stream_id, assignment_epoch, claim_sequence
);
`

const migrationV12 = `
CREATE TABLE controller_claim_retirement_state (
    singleton INTEGER NOT NULL PRIMARY KEY CHECK (singleton = 1),
    last_sequence INTEGER NOT NULL CHECK (last_sequence >= 0),
    last_retired_at TEXT,
    CHECK (
        (last_sequence = 0 AND last_retired_at IS NULL) OR
        (last_sequence > 0 AND last_retired_at IS NOT NULL AND
            length(last_retired_at) > 0)
    )
) STRICT;

INSERT INTO controller_claim_retirement_state (
    singleton, last_sequence, last_retired_at
) VALUES (1, 0, NULL);

CREATE TABLE controller_claim_retirement_checkpoints (
    sequence INTEGER NOT NULL PRIMARY KEY CHECK (sequence > 0),
    checkpoint_id TEXT NOT NULL UNIQUE
        CHECK (length(checkpoint_id) = 64)
        CHECK (checkpoint_id = lower(checkpoint_id))
        CHECK (checkpoint_id NOT GLOB '*[^0-9a-f]*'),
    plan_digest TEXT NOT NULL UNIQUE
        CHECK (length(plan_digest) = 71)
        CHECK (substr(plan_digest, 1, 7) = 'sha256:')
        CHECK (substr(plan_digest, 8) = lower(substr(plan_digest, 8)))
        CHECK (substr(plan_digest, 8) NOT GLOB '*[^0-9a-f]*'),
    database_id TEXT NOT NULL
        CHECK (length(database_id) = 32)
        CHECK (database_id = lower(database_id))
        CHECK (database_id NOT GLOB '*[^0-9a-f]*'),
    stream_id TEXT NOT NULL
        CHECK (length(stream_id) = 32)
        CHECK (stream_id = lower(stream_id))
        CHECK (stream_id NOT GLOB '*[^0-9a-f]*'),
    assignment_epoch TEXT NOT NULL
        CHECK (length(assignment_epoch) = 64)
        CHECK (assignment_epoch = lower(assignment_epoch))
        CHECK (assignment_epoch NOT GLOB '*[^0-9a-f]*'),
    executor_id TEXT NOT NULL CHECK (length(executor_id) BETWEEN 1 AND 128),
    controller_epoch TEXT NOT NULL
        CHECK (length(controller_epoch) = 64)
        CHECK (controller_epoch = lower(controller_epoch))
        CHECK (controller_epoch NOT GLOB '*[^0-9a-f]*'),
    baseline_sequence INTEGER NOT NULL CHECK (baseline_sequence > 0),
    claim_stream_last_sequence INTEGER NOT NULL
        CHECK (claim_stream_last_sequence >= baseline_sequence),
    previous_retired_through_sequence INTEGER NOT NULL CHECK (previous_retired_through_sequence >= 0),
    retired_through_sequence INTEGER NOT NULL CHECK (retired_through_sequence >= baseline_sequence),
    acknowledged_through_sequence INTEGER NOT NULL
        CHECK (acknowledged_through_sequence >= retired_through_sequence),
    boundary_acknowledgement_id TEXT NOT NULL
        CHECK (length(boundary_acknowledgement_id) = 64)
        CHECK (boundary_acknowledgement_id = lower(boundary_acknowledgement_id))
        CHECK (boundary_acknowledgement_id NOT GLOB '*[^0-9a-f]*'),
    previous_checkpoint_id TEXT
        CHECK (
            previous_checkpoint_id IS NULL OR (
                length(previous_checkpoint_id) = 64 AND
                previous_checkpoint_id = lower(previous_checkpoint_id) AND
                previous_checkpoint_id NOT GLOB '*[^0-9a-f]*'
            )
        ),
    claim_count INTEGER NOT NULL CHECK (claim_count > 0),
    actor_id TEXT NOT NULL CHECK (length(actor_id) BETWEEN 1 AND 128),
    reason TEXT NOT NULL CHECK (length(reason) BETWEEN 1 AND 1024),
    retired_at TEXT NOT NULL CHECK (length(retired_at) > 0),
    CHECK (previous_retired_through_sequence >= baseline_sequence - 1),
    CHECK (retired_through_sequence > previous_retired_through_sequence),
    CHECK (retired_through_sequence <= claim_stream_last_sequence),
    CHECK (claim_count = retired_through_sequence - previous_retired_through_sequence),
    CHECK (
        (previous_retired_through_sequence = baseline_sequence - 1 AND
            previous_checkpoint_id IS NULL) OR
        (previous_retired_through_sequence >= baseline_sequence AND
            previous_checkpoint_id IS NOT NULL)
    ),
    FOREIGN KEY (stream_id, assignment_epoch)
        REFERENCES controller_claim_stream_positions(stream_id, assignment_epoch),
    FOREIGN KEY (boundary_acknowledgement_id)
        REFERENCES controller_claim_outcome_acknowledgements(acknowledgement_id),
    FOREIGN KEY (previous_checkpoint_id)
        REFERENCES controller_claim_retirement_checkpoints(checkpoint_id)
) STRICT;

CREATE TABLE controller_claim_retirement_positions (
    stream_id TEXT NOT NULL,
    assignment_epoch TEXT NOT NULL,
    baseline_sequence INTEGER NOT NULL CHECK (baseline_sequence > 0),
    retired_through_sequence INTEGER NOT NULL CHECK (retired_through_sequence >= 0),
    last_checkpoint_id TEXT,
    advanced_at TEXT,
    PRIMARY KEY (stream_id, assignment_epoch),
    CHECK (retired_through_sequence >= baseline_sequence - 1),
    CHECK (
        (retired_through_sequence = baseline_sequence - 1 AND
            last_checkpoint_id IS NULL AND advanced_at IS NULL) OR
        (retired_through_sequence >= baseline_sequence AND
            last_checkpoint_id IS NOT NULL AND
            length(last_checkpoint_id) = 64 AND
            last_checkpoint_id = lower(last_checkpoint_id) AND
            last_checkpoint_id NOT GLOB '*[^0-9a-f]*' AND
            advanced_at IS NOT NULL AND length(advanced_at) > 0)
    ),
    FOREIGN KEY (stream_id, assignment_epoch)
        REFERENCES controller_claim_stream_positions(stream_id, assignment_epoch),
    FOREIGN KEY (last_checkpoint_id)
        REFERENCES controller_claim_retirement_checkpoints(checkpoint_id)
) STRICT;

INSERT INTO controller_claim_retirement_positions (
    stream_id, assignment_epoch, baseline_sequence,
    retired_through_sequence, last_checkpoint_id, advanced_at
)
SELECT stream_id, assignment_epoch, baseline_sequence,
       baseline_sequence - 1, NULL, NULL
FROM controller_claim_stream_positions;

CREATE INDEX controller_claim_retirement_checkpoints_stream_idx
ON controller_claim_retirement_checkpoints(
    stream_id, assignment_epoch, retired_through_sequence
);
`

type schemaMigration struct {
	version   int
	name      string
	statement string
}

var schemaMigrations = [...]schemaMigration{
	{version: 1, name: migrationV1Name, statement: migrationV1},
	{version: 2, name: migrationV2Name, statement: migrationV2},
	{version: 3, name: migrationV3Name, statement: migrationV3},
	{version: 4, name: migrationV4Name, statement: migrationV4},
	{version: 5, name: migrationV5Name, statement: migrationV5},
	{version: 6, name: migrationV6Name, statement: migrationV6},
	{version: 7, name: migrationV7Name, statement: migrationV7},
	{version: 8, name: migrationV8Name, statement: migrationV8},
	{version: 9, name: migrationV9Name, statement: migrationV9},
	{version: 10, name: migrationV10Name, statement: migrationV10},
	{version: 11, name: migrationV11Name, statement: migrationV11},
	{version: 12, name: migrationV12Name, statement: migrationV12},
}

type metadata struct {
	databaseID   string
	schema       int
	createdAt    time.Time
	createdAtRaw string
}

func initializeOrValidateSchema(
	ctx context.Context,
	database *sql.DB,
	options openOptions,
) (metadata, error) {
	identity, err := readSchemaIdentity(ctx, database)
	if err != nil {
		return metadata{}, fmt.Errorf("read controller database identity: %w", err)
	}
	if identity.applicationID == 0 && identity.version == 0 {
		if options.existing {
			return metadata{}, fmt.Errorf("%w: existing database has no controller identity", ErrWrongDatabase)
		}
		empty, err := databaseIsEmpty(ctx, database)
		if err != nil {
			return metadata{}, fmt.Errorf("inspect new controller database: %w", err)
		}
		if !empty {
			return metadata{}, fmt.Errorf("%w: database contains objects but has no controller identity", ErrWrongDatabase)
		}
		if err := initializeSchema(ctx, database, options); err != nil {
			return metadata{}, fmt.Errorf("initialize controller database schema: %w", err)
		}
		identity, err = readSchemaIdentity(ctx, database)
		if err != nil {
			return metadata{}, fmt.Errorf("read initialized controller database identity: %w", err)
		}
	}
	if identity.applicationID != applicationID {
		return metadata{}, fmt.Errorf(
			"%w: application_id is %d, expected %d",
			ErrWrongDatabase,
			identity.applicationID,
			applicationID,
		)
	}
	if identity.version < oldestSchema || identity.version > currentSchema {
		return metadata{}, fmt.Errorf(
			"%w: schema version is %d, supported range is %d-%d",
			ErrUnsupportedSchema,
			identity.version,
			oldestSchema,
			currentSchema,
		)
	}
	result, err := validateSchemaMetadata(ctx, database, identity.version)
	if err != nil {
		return metadata{}, err
	}
	if identity.version < currentSchema {
		return metadata{}, fmt.Errorf(
			"%w: schema version is %d, current version is %d",
			ErrMigrationRequired,
			identity.version,
			currentSchema,
		)
	}
	return result, nil
}

type schemaIdentity struct {
	applicationID int64
	version       int
}

func readSchemaIdentity(ctx context.Context, queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (schemaIdentity, error) {
	var identity schemaIdentity
	if err := queryer.QueryRowContext(ctx, `PRAGMA application_id`).Scan(&identity.applicationID); err != nil {
		return schemaIdentity{}, err
	}
	if err := queryer.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&identity.version); err != nil {
		return schemaIdentity{}, err
	}
	return identity, nil
}

func databaseIsEmpty(ctx context.Context, database *sql.DB) (bool, error) {
	var count int
	err := database.QueryRowContext(ctx, `
SELECT count(*)
FROM sqlite_schema
WHERE name NOT LIKE 'sqlite_%'
`).Scan(&count)
	return count == 0, err
}

func initializeSchema(ctx context.Context, database *sql.DB, options openOptions) error {
	return initializeSchemaThrough(ctx, database, options, currentSchema)
}

func initializeSchemaThrough(
	ctx context.Context,
	database *sql.DB,
	options openOptions,
	targetVersion int,
) error {
	if targetVersion < oldestSchema || targetVersion > currentSchema {
		return fmt.Errorf("invalid controller schema initialization target %d", targetVersion)
	}
	databaseID, err := newDatabaseID(options.random)
	if err != nil {
		return err
	}
	createdAt := options.now().UTC().Format(time.RFC3339Nano)
	tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck

	for _, migration := range schemaMigrations {
		if migration.version > targetVersion {
			break
		}
		if _, err := tx.ExecContext(ctx, migration.statement); err != nil {
			return fmt.Errorf("apply migration %d (%s): %w", migration.version, migration.name, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO controller_metadata (
    singleton,
    database_id,
    schema_version,
    created_at
) VALUES (1, ?, ?, ?)
`, databaseID, targetVersion, createdAt); err != nil {
		return err
	}
	for _, migration := range schemaMigrations {
		if migration.version > targetVersion {
			break
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO controller_schema_migrations (
    version,
    name,
    checksum,
    applied_at
	) VALUES (?, ?, ?, ?)
	`, migration.version, migration.name, migrationChecksum(migration.statement), createdAt); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA application_id=%d`, applicationID)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version=%d`, targetVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

func newDatabaseID(random io.Reader) (string, error) {
	buffer := make([]byte, databaseIdentityLen)
	if _, err := io.ReadFull(random, buffer); err != nil {
		return "", fmt.Errorf("generate controller database identity: %w", err)
	}
	return hex.EncodeToString(buffer), nil
}

type schemaQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func validateSchemaMetadata(ctx context.Context, database schemaQueryer, version int) (metadata, error) {
	var result metadata
	if err := database.QueryRowContext(ctx, `
SELECT database_id, schema_version, created_at
FROM controller_metadata
WHERE singleton = 1
`).Scan(&result.databaseID, &result.schema, &result.createdAtRaw); err != nil {
		return metadata{}, fmt.Errorf("read controller metadata: %w", err)
	}
	if result.schema != version {
		return metadata{}, fmt.Errorf(
			"%w: metadata version is %d, user_version is %d",
			ErrUnsupportedSchema,
			result.schema,
			version,
		)
	}
	decodedID, err := hex.DecodeString(result.databaseID)
	if err != nil || len(decodedID) != databaseIdentityLen || result.databaseID != strings.ToLower(result.databaseID) {
		return metadata{}, fmt.Errorf("%w: invalid database identity", ErrWrongDatabase)
	}
	result.createdAt, err = parseCanonicalTime(result.createdAtRaw)
	if err != nil {
		return metadata{}, fmt.Errorf("%w: invalid database creation time: %v", ErrWrongDatabase, err)
	}

	rows, err := database.QueryContext(ctx, `
SELECT version, name, checksum, applied_at
FROM controller_schema_migrations
ORDER BY version
`)
	if err != nil {
		return metadata{}, fmt.Errorf("read controller schema migrations: %w", err)
	}
	defer rows.Close()

	count := 0
	var previousAppliedAt time.Time
	for rows.Next() {
		count++
		var migrationVersion int
		var name, checksum, appliedAt string
		if err := rows.Scan(&migrationVersion, &name, &checksum, &appliedAt); err != nil {
			return metadata{}, fmt.Errorf("scan controller schema migration: %w", err)
		}
		if count > len(schemaMigrations) {
			return metadata{}, fmt.Errorf("%w: unexpected migration record at version %d", ErrUnsupportedSchema, migrationVersion)
		}
		expected := schemaMigrations[count-1]
		if migrationVersion != expected.version || name != expected.name || checksum != migrationChecksum(expected.statement) {
			return metadata{}, fmt.Errorf("%w: unexpected migration record at version %d", ErrUnsupportedSchema, migrationVersion)
		}
		if migrationVersion == 1 && appliedAt != result.createdAtRaw {
			return metadata{}, fmt.Errorf("%w: migration time does not match database creation time", ErrWrongDatabase)
		}
		parsedAppliedAt, err := parseCanonicalTime(appliedAt)
		if err != nil {
			return metadata{}, fmt.Errorf("%w: invalid migration time: %v", ErrWrongDatabase, err)
		}
		if count > 1 && parsedAppliedAt.Before(previousAppliedAt) {
			return metadata{}, fmt.Errorf("%w: migration times are not monotonic", ErrWrongDatabase)
		}
		previousAppliedAt = parsedAppliedAt
	}
	if err := rows.Err(); err != nil {
		return metadata{}, fmt.Errorf("iterate controller schema migrations: %w", err)
	}
	if count != version {
		return metadata{}, fmt.Errorf(
			"%w: found %d migration records for schema version %d",
			ErrUnsupportedSchema,
			count,
			version,
		)
	}
	return result, nil
}

func parseCanonicalTime(value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, err
	}
	if value != parsed.UTC().Format(time.RFC3339Nano) {
		return time.Time{}, fmt.Errorf("timestamp is not canonical UTC")
	}
	return parsed, nil
}

func migrationChecksum(statement string) string {
	digest := sha256.Sum256([]byte(statement))
	return hex.EncodeToString(digest[:])
}
