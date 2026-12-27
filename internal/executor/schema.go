package executor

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
	executorApplicationID = 0x5047454A
	oldestSchema          = 1
	currentSchema         = 11
	journalIdentityBytes  = 16
	migrationV1Name       = "durable-assignment-heartbeat-outbox"
	migrationV2Name       = "durable-startup-disposition"
	migrationV3Name       = "durable-assignment-claim-outbox"
	migrationV4Name       = "authoritative-assignment-claim-resolution"
	migrationV5Name       = "restore-lineage-bound-assignment-claims"
	migrationV6Name       = "restore-safe-assignment-claim-sequence"
	migrationV7Name       = "durable-claim-outcome-acknowledgement"
	migrationV8Name       = "distinct-retired-claim-receipt"
	migrationV9Name       = "distinct-retired-claim-acknowledgement"
	migrationV10Name      = "unavailable-claim-outcome-after-restore"
	migrationV11Name      = "post-startup-assignment-acquisition"
)

var (
	// ErrWrongJournal identifies a database without the expected executor
	// journal identity or canonical metadata.
	ErrWrongJournal = errors.New("not a pgdrill executor journal")
	// ErrUnsupportedJournalSchema identifies a valid journal whose schema is not
	// readable by this implementation.
	ErrUnsupportedJournalSchema = errors.New("unsupported executor journal schema")
	// ErrJournalMigrationRequired identifies a supported older journal that
	// must be upgraded with a verified pre-upgrade backup before Open.
	ErrJournalMigrationRequired = errors.New("executor journal migration required")
)

const migrationV1 = `
CREATE TABLE executor_metadata (
    singleton INTEGER NOT NULL PRIMARY KEY CHECK (singleton = 1),
    journal_id TEXT NOT NULL
        CHECK (length(journal_id) = 32)
        CHECK (journal_id = lower(journal_id))
        CHECK (journal_id NOT GLOB '*[^0-9a-f]*'),
    executor_id TEXT NOT NULL CHECK (length(executor_id) BETWEEN 1 AND 128),
    schema_version INTEGER NOT NULL CHECK (schema_version = 1),
    created_at TEXT NOT NULL CHECK (length(created_at) > 0)
) STRICT;

CREATE TABLE executor_schema_migrations (
    version INTEGER NOT NULL PRIMARY KEY CHECK (version = 1),
    name TEXT NOT NULL UNIQUE CHECK (length(name) > 0),
    checksum TEXT NOT NULL
        CHECK (length(checksum) = 64)
        CHECK (checksum = lower(checksum))
        CHECK (checksum NOT GLOB '*[^0-9a-f]*'),
    applied_at TEXT NOT NULL CHECK (length(applied_at) > 0)
) STRICT;

CREATE TABLE executor_assignments (
    claim_id TEXT NOT NULL PRIMARY KEY
        CHECK (length(claim_id) = 30)
        CHECK (substr(claim_id, 1, 6) = 'claim-')
        CHECK (substr(claim_id, 7) = lower(substr(claim_id, 7)))
        CHECK (substr(claim_id, 7) NOT GLOB '*[^0-9a-f]*'),
    assignment_digest TEXT NOT NULL UNIQUE
        CHECK (length(assignment_digest) = 71)
        CHECK (substr(assignment_digest, 1, 7) = 'sha256:')
        CHECK (substr(assignment_digest, 8) = lower(substr(assignment_digest, 8)))
        CHECK (substr(assignment_digest, 8) NOT GLOB '*[^0-9a-f]*'),
    attempt_id TEXT NOT NULL
        CHECK (length(attempt_id) = 32)
        CHECK (substr(attempt_id, 1, 8) = 'attempt-')
        CHECK (substr(attempt_id, 9) = lower(substr(attempt_id, 9)))
        CHECK (substr(attempt_id, 9) NOT GLOB '*[^0-9a-f]*'),
    run_id TEXT NOT NULL CHECK (length(run_id) BETWEEN 1 AND 512),
    spec_digest TEXT NOT NULL
        CHECK (length(spec_digest) = 71)
        CHECK (substr(spec_digest, 1, 7) = 'sha256:')
        CHECK (substr(spec_digest, 8) = lower(substr(spec_digest, 8)))
        CHECK (substr(spec_digest, 8) NOT GLOB '*[^0-9a-f]*'),
    mutation_scope TEXT NOT NULL CHECK (length(mutation_scope) BETWEEN 1 AND 512),
    lease_id TEXT NOT NULL
        CHECK (length(lease_id) = 64)
        CHECK (lease_id = lower(lease_id))
        CHECK (lease_id NOT GLOB '*[^0-9a-f]*'),
    holder_id TEXT NOT NULL CHECK (length(holder_id) BETWEEN 1 AND 128),
    lease_generation INTEGER NOT NULL CHECK (lease_generation > 0),
    fencing_token INTEGER NOT NULL CHECK (fencing_token > 0),
    issued_at TEXT NOT NULL CHECK (length(issued_at) > 0),
    initial_expires_at TEXT NOT NULL CHECK (length(initial_expires_at) > 0),
    known_expires_at TEXT NOT NULL CHECK (length(known_expires_at) > 0),
    admitted_at TEXT NOT NULL CHECK (length(admitted_at) > 0),
    payload BLOB NOT NULL CHECK (length(payload) > 0),
    payload_sha256 TEXT NOT NULL
        CHECK (length(payload_sha256) = 64)
        CHECK (payload_sha256 = lower(payload_sha256))
        CHECK (payload_sha256 NOT GLOB '*[^0-9a-f]*')
) STRICT;

CREATE TABLE executor_heartbeat_state (
    claim_id TEXT NOT NULL PRIMARY KEY,
    last_sequence INTEGER NOT NULL CHECK (last_sequence >= 0),
    acknowledged_sequence INTEGER NOT NULL CHECK (acknowledged_sequence >= 0),
    CHECK (acknowledged_sequence <= last_sequence),
    FOREIGN KEY (claim_id) REFERENCES executor_assignments(claim_id)
        ON DELETE RESTRICT
) STRICT;

CREATE TABLE executor_heartbeats (
    heartbeat_id TEXT NOT NULL PRIMARY KEY
        CHECK (length(heartbeat_id) = 34)
        CHECK (substr(heartbeat_id, 1, 10) = 'heartbeat-')
        CHECK (substr(heartbeat_id, 11) = lower(substr(heartbeat_id, 11)))
        CHECK (substr(heartbeat_id, 11) NOT GLOB '*[^0-9a-f]*'),
    claim_id TEXT NOT NULL,
    sequence INTEGER NOT NULL CHECK (sequence > 0),
    created_at TEXT NOT NULL CHECK (length(created_at) > 0),
    acknowledged_at TEXT,
    receipt_id TEXT,
    receipt_payload BLOB,
    receipt_sha256 TEXT,
    UNIQUE (claim_id, sequence),
    CHECK (
        (acknowledged_at IS NULL AND receipt_id IS NULL AND
            receipt_payload IS NULL AND receipt_sha256 IS NULL) OR
        (acknowledged_at IS NOT NULL AND length(acknowledged_at) > 0 AND
            receipt_id IS NOT NULL AND length(receipt_id) = 64 AND
            receipt_id = lower(receipt_id) AND
            receipt_id NOT GLOB '*[^0-9a-f]*' AND
            receipt_payload IS NOT NULL AND length(receipt_payload) > 0 AND
            receipt_sha256 IS NOT NULL AND length(receipt_sha256) = 64 AND
            receipt_sha256 = lower(receipt_sha256) AND
            receipt_sha256 NOT GLOB '*[^0-9a-f]*')
    ),
    FOREIGN KEY (claim_id) REFERENCES executor_assignments(claim_id)
        ON DELETE RESTRICT
) STRICT;

CREATE UNIQUE INDEX executor_heartbeats_one_pending_per_claim
ON executor_heartbeats(claim_id)
WHERE acknowledged_at IS NULL;

CREATE INDEX executor_heartbeats_claim_sequence
ON executor_heartbeats(claim_id, sequence);
`

const migrationV2 = `
ALTER TABLE executor_metadata RENAME TO executor_metadata_v1;

CREATE TABLE executor_metadata (
    singleton INTEGER NOT NULL PRIMARY KEY CHECK (singleton = 1),
    journal_id TEXT NOT NULL
        CHECK (length(journal_id) = 32)
        CHECK (journal_id = lower(journal_id))
        CHECK (journal_id NOT GLOB '*[^0-9a-f]*'),
    executor_id TEXT NOT NULL CHECK (length(executor_id) BETWEEN 1 AND 128),
    schema_version INTEGER NOT NULL CHECK (schema_version > 0),
    created_at TEXT NOT NULL CHECK (length(created_at) > 0)
) STRICT;

INSERT INTO executor_metadata (
    singleton, journal_id, executor_id, schema_version, created_at
)
SELECT singleton, journal_id, executor_id, schema_version, created_at
FROM executor_metadata_v1;

DROP TABLE executor_metadata_v1;

ALTER TABLE executor_schema_migrations RENAME TO executor_schema_migrations_v1;

CREATE TABLE executor_schema_migrations (
    version INTEGER NOT NULL PRIMARY KEY CHECK (version > 0),
    name TEXT NOT NULL UNIQUE CHECK (length(name) > 0),
    checksum TEXT NOT NULL
        CHECK (length(checksum) = 64)
        CHECK (checksum = lower(checksum))
        CHECK (checksum NOT GLOB '*[^0-9a-f]*'),
    applied_at TEXT NOT NULL CHECK (length(applied_at) > 0)
) STRICT;

INSERT INTO executor_schema_migrations (
    version, name, checksum, applied_at
)
SELECT version, name, checksum, applied_at
FROM executor_schema_migrations_v1;

DROP TABLE executor_schema_migrations_v1;

CREATE TABLE executor_startup_state (
    singleton INTEGER NOT NULL PRIMARY KEY CHECK (singleton = 1),
    generation INTEGER NOT NULL CHECK (generation >= 0),
    session_id TEXT,
    controller_id TEXT,
    phase TEXT NOT NULL CHECK (phase IN ('idle', 'unresolved', 'reconciling', 'ready', 'supervising')),
    snapshot_digest TEXT,
    assignment_count INTEGER,
    started_at TEXT,
    committed_at TEXT,
    disposition_digest TEXT,
    CHECK (
        (generation = 0 AND session_id IS NULL AND controller_id IS NULL AND
            phase = 'idle' AND
            snapshot_digest IS NULL AND assignment_count IS NULL AND
            started_at IS NULL AND committed_at IS NULL AND
            disposition_digest IS NULL) OR
        (generation > 0 AND session_id IS NULL AND controller_id IS NULL AND
            phase = 'unresolved' AND snapshot_digest IS NULL AND
            assignment_count IS NULL AND started_at IS NULL AND
            committed_at IS NULL AND disposition_digest IS NULL) OR
        (generation > 0 AND session_id IS NOT NULL AND
            length(session_id) = 32 AND
            substr(session_id, 1, 8) = 'startup-' AND
            substr(session_id, 9) = lower(substr(session_id, 9)) AND
            substr(session_id, 9) NOT GLOB '*[^0-9a-f]*' AND
            controller_id IS NOT NULL AND length(controller_id) = 32 AND
            controller_id = lower(controller_id) AND
            controller_id NOT GLOB '*[^0-9a-f]*' AND
            snapshot_digest IS NOT NULL AND
            length(snapshot_digest) = 71 AND
            substr(snapshot_digest, 1, 7) = 'sha256:' AND
            substr(snapshot_digest, 8) = lower(substr(snapshot_digest, 8)) AND
            substr(snapshot_digest, 8) NOT GLOB '*[^0-9a-f]*' AND
            assignment_count IS NOT NULL AND assignment_count >= 0 AND
            started_at IS NOT NULL AND length(started_at) > 0 AND
            ((phase = 'reconciling' AND committed_at IS NULL AND
                disposition_digest IS NULL) OR
             (phase IN ('ready', 'supervising') AND committed_at IS NOT NULL AND
                length(committed_at) > 0 AND disposition_digest IS NOT NULL AND
                length(disposition_digest) = 71 AND
                substr(disposition_digest, 1, 7) = 'sha256:' AND
                substr(disposition_digest, 8) = lower(substr(disposition_digest, 8)) AND
                substr(disposition_digest, 8) NOT GLOB '*[^0-9a-f]*')))
    )
) STRICT;

INSERT INTO executor_startup_state (
    singleton, generation, session_id, controller_id, phase, snapshot_digest,
    assignment_count, started_at, committed_at, disposition_digest
) VALUES (1, 0, NULL, NULL, 'idle', NULL, NULL, NULL, NULL, NULL);

CREATE TABLE executor_startup_dispositions (
    claim_id TEXT NOT NULL PRIMARY KEY,
    generation INTEGER NOT NULL CHECK (generation > 0),
    session_id TEXT NOT NULL
        CHECK (length(session_id) = 32)
        CHECK (substr(session_id, 1, 8) = 'startup-')
        CHECK (substr(session_id, 9) = lower(substr(session_id, 9)))
        CHECK (substr(session_id, 9) NOT GLOB '*[^0-9a-f]*'),
    disposition TEXT NOT NULL CHECK (disposition IN ('active', 'inactive')),
    observed_at TEXT NOT NULL CHECK (length(observed_at) > 0),
    observation_payload BLOB NOT NULL CHECK (length(observation_payload) > 0),
    observation_sha256 TEXT NOT NULL
        CHECK (length(observation_sha256) = 64)
        CHECK (observation_sha256 = lower(observation_sha256))
        CHECK (observation_sha256 NOT GLOB '*[^0-9a-f]*'),
    FOREIGN KEY (claim_id) REFERENCES executor_assignments(claim_id)
        ON DELETE RESTRICT
) STRICT;

CREATE INDEX executor_startup_dispositions_session
ON executor_startup_dispositions(generation, session_id, claim_id);
`

const migrationV3 = `
CREATE TABLE executor_assignment_claims (
    claim_id TEXT NOT NULL PRIMARY KEY
        CHECK (length(claim_id) = 30)
        CHECK (substr(claim_id, 1, 6) = 'claim-')
        CHECK (substr(claim_id, 7) = lower(substr(claim_id, 7)))
        CHECK (substr(claim_id, 7) NOT GLOB '*[^0-9a-f]*'),
    holder_id TEXT NOT NULL CHECK (length(holder_id) BETWEEN 1 AND 128),
    lease_duration_ns INTEGER NOT NULL
        CHECK (lease_duration_ns BETWEEN 1000000000 AND 3600000000000),
    prepared_at TEXT NOT NULL CHECK (length(prepared_at) > 0),
    assignment_digest TEXT UNIQUE,
    resolved_at TEXT,
    CHECK (
        (assignment_digest IS NULL AND resolved_at IS NULL) OR
        (assignment_digest IS NOT NULL AND
            length(assignment_digest) = 71 AND
            substr(assignment_digest, 1, 7) = 'sha256:' AND
            substr(assignment_digest, 8) = lower(substr(assignment_digest, 8)) AND
            substr(assignment_digest, 8) NOT GLOB '*[^0-9a-f]*' AND
            resolved_at IS NOT NULL AND length(resolved_at) > 0)
    ),
    FOREIGN KEY (assignment_digest) REFERENCES executor_assignments(assignment_digest)
        ON DELETE RESTRICT
) STRICT;

CREATE UNIQUE INDEX executor_assignment_claims_one_pending
ON executor_assignment_claims((1))
WHERE assignment_digest IS NULL;
`

const migrationV4 = `
DROP INDEX executor_assignment_claims_one_pending;

ALTER TABLE executor_assignment_claims
RENAME TO executor_assignment_claims_v3;

CREATE TABLE executor_assignment_claims (
    claim_id TEXT NOT NULL PRIMARY KEY
        CHECK (length(claim_id) = 30)
        CHECK (substr(claim_id, 1, 6) = 'claim-')
        CHECK (substr(claim_id, 7) = lower(substr(claim_id, 7)))
        CHECK (substr(claim_id, 7) NOT GLOB '*[^0-9a-f]*'),
    holder_id TEXT NOT NULL CHECK (length(holder_id) BETWEEN 1 AND 128),
    lease_duration_ns INTEGER NOT NULL
        CHECK (lease_duration_ns BETWEEN 1000000000 AND 3600000000000),
    prepared_at TEXT NOT NULL CHECK (length(prepared_at) > 0),
    resolution_kind TEXT CHECK (resolution_kind IN ('assignment', 'claim_resolution')),
    assignment_digest TEXT UNIQUE,
    resolution_payload BLOB,
    resolution_sha256 TEXT,
    resolved_at TEXT,
    CHECK (
        (resolution_kind IS NULL AND assignment_digest IS NULL AND
            resolution_payload IS NULL AND resolution_sha256 IS NULL AND
            resolved_at IS NULL) OR
        (resolution_kind = 'assignment' AND
            assignment_digest IS NOT NULL AND
            length(assignment_digest) = 71 AND
            substr(assignment_digest, 1, 7) = 'sha256:' AND
            substr(assignment_digest, 8) = lower(substr(assignment_digest, 8)) AND
            substr(assignment_digest, 8) NOT GLOB '*[^0-9a-f]*' AND
            resolution_payload IS NULL AND resolution_sha256 IS NULL AND
            resolved_at IS NOT NULL AND length(resolved_at) > 0) OR
        (resolution_kind = 'claim_resolution' AND assignment_digest IS NULL AND
            resolution_payload IS NOT NULL AND length(resolution_payload) > 0 AND
            resolution_sha256 IS NOT NULL AND length(resolution_sha256) = 64 AND
            resolution_sha256 = lower(resolution_sha256) AND
            resolution_sha256 NOT GLOB '*[^0-9a-f]*' AND
            resolved_at IS NOT NULL AND length(resolved_at) > 0)
    ),
    FOREIGN KEY (assignment_digest) REFERENCES executor_assignments(assignment_digest)
        ON DELETE RESTRICT
) STRICT;

INSERT INTO executor_assignment_claims (
    claim_id, holder_id, lease_duration_ns, prepared_at,
    resolution_kind, assignment_digest, resolution_payload,
    resolution_sha256, resolved_at
)
SELECT claim_id, holder_id, lease_duration_ns, prepared_at,
       CASE WHEN assignment_digest IS NULL THEN NULL ELSE 'assignment' END,
       assignment_digest, NULL, NULL, resolved_at
FROM executor_assignment_claims_v3;

DROP TABLE executor_assignment_claims_v3;

CREATE UNIQUE INDEX executor_assignment_claims_one_pending
ON executor_assignment_claims((1))
WHERE resolution_kind IS NULL;
`

const migrationV5 = `
ALTER TABLE executor_assignment_claims
ADD COLUMN claim_protocol INTEGER NOT NULL DEFAULT 1
    CHECK (claim_protocol IN (1, 2));

ALTER TABLE executor_assignment_claims
ADD COLUMN controller_id TEXT
    CHECK (
        controller_id IS NULL OR (
            length(controller_id) = 32 AND
            controller_id = lower(controller_id) AND
            controller_id NOT GLOB '*[^0-9a-f]*'
        )
    );

ALTER TABLE executor_assignment_claims
ADD COLUMN assignment_epoch TEXT
    CHECK (
        (claim_protocol = 1 AND controller_id IS NULL AND assignment_epoch IS NULL) OR (
            claim_protocol = 2 AND controller_id IS NOT NULL AND
            assignment_epoch IS NOT NULL AND
            length(assignment_epoch) = 64 AND
            assignment_epoch = lower(assignment_epoch) AND
            assignment_epoch NOT GLOB '*[^0-9a-f]*'
        )
    );
`

const migrationV6 = `
DROP INDEX executor_assignment_claims_one_pending;

ALTER TABLE executor_assignment_claims
RENAME TO executor_assignment_claims_v5;

CREATE TABLE executor_assignment_claims (
    claim_id TEXT NOT NULL PRIMARY KEY
        CHECK (length(claim_id) = 30)
        CHECK (substr(claim_id, 1, 6) = 'claim-')
        CHECK (substr(claim_id, 7) = lower(substr(claim_id, 7)))
        CHECK (substr(claim_id, 7) NOT GLOB '*[^0-9a-f]*'),
    holder_id TEXT NOT NULL CHECK (length(holder_id) BETWEEN 1 AND 128),
    lease_duration_ns INTEGER NOT NULL
        CHECK (lease_duration_ns BETWEEN 1000000000 AND 3600000000000),
    prepared_at TEXT NOT NULL CHECK (length(prepared_at) > 0),
    resolution_kind TEXT CHECK (resolution_kind IN ('assignment', 'claim_resolution')),
    assignment_digest TEXT UNIQUE,
    resolution_payload BLOB,
    resolution_sha256 TEXT,
    resolved_at TEXT,
    claim_protocol INTEGER NOT NULL CHECK (claim_protocol IN (1, 2, 3)),
    controller_id TEXT
        CHECK (
            controller_id IS NULL OR (
                length(controller_id) = 32 AND
                controller_id = lower(controller_id) AND
                controller_id NOT GLOB '*[^0-9a-f]*'
            )
        ),
    assignment_epoch TEXT,
    claim_stream_id TEXT
        CHECK (
            claim_stream_id IS NULL OR (
                length(claim_stream_id) = 32 AND
                claim_stream_id = lower(claim_stream_id) AND
                claim_stream_id NOT GLOB '*[^0-9a-f]*'
            )
        ),
    claim_sequence INTEGER,
    CHECK (
        (resolution_kind IS NULL AND assignment_digest IS NULL AND
            resolution_payload IS NULL AND resolution_sha256 IS NULL AND
            resolved_at IS NULL) OR
        (resolution_kind = 'assignment' AND
            assignment_digest IS NOT NULL AND
            length(assignment_digest) = 71 AND
            substr(assignment_digest, 1, 7) = 'sha256:' AND
            substr(assignment_digest, 8) = lower(substr(assignment_digest, 8)) AND
            substr(assignment_digest, 8) NOT GLOB '*[^0-9a-f]*' AND
            resolution_payload IS NULL AND resolution_sha256 IS NULL AND
            resolved_at IS NOT NULL AND length(resolved_at) > 0) OR
        (resolution_kind = 'claim_resolution' AND assignment_digest IS NULL AND
            resolution_payload IS NOT NULL AND length(resolution_payload) > 0 AND
            resolution_sha256 IS NOT NULL AND length(resolution_sha256) = 64 AND
            resolution_sha256 = lower(resolution_sha256) AND
            resolution_sha256 NOT GLOB '*[^0-9a-f]*' AND
            resolved_at IS NOT NULL AND length(resolved_at) > 0)
    ),
    CHECK (
        (claim_protocol = 1 AND controller_id IS NULL AND assignment_epoch IS NULL AND
            claim_stream_id IS NULL AND claim_sequence IS NULL) OR
        (claim_protocol = 2 AND controller_id IS NOT NULL AND assignment_epoch IS NOT NULL AND
            length(assignment_epoch) = 64 AND
            assignment_epoch = lower(assignment_epoch) AND
            assignment_epoch NOT GLOB '*[^0-9a-f]*' AND
            claim_stream_id IS NULL AND claim_sequence IS NULL) OR
        (claim_protocol = 3 AND controller_id IS NOT NULL AND assignment_epoch IS NOT NULL AND
            length(assignment_epoch) = 64 AND
            assignment_epoch = lower(assignment_epoch) AND
            assignment_epoch NOT GLOB '*[^0-9a-f]*' AND
            claim_stream_id IS NOT NULL AND claim_sequence IS NOT NULL AND
            claim_sequence > 0)
    ),
    FOREIGN KEY (assignment_digest) REFERENCES executor_assignments(assignment_digest)
        ON DELETE RESTRICT
) STRICT;

INSERT INTO executor_assignment_claims (
    claim_id, holder_id, lease_duration_ns, prepared_at,
    resolution_kind, assignment_digest, resolution_payload,
    resolution_sha256, resolved_at, claim_protocol, controller_id,
    assignment_epoch, claim_stream_id, claim_sequence
)
SELECT claim_id, holder_id, lease_duration_ns, prepared_at,
       resolution_kind, assignment_digest, resolution_payload,
       resolution_sha256, resolved_at, claim_protocol, controller_id,
       assignment_epoch, NULL, NULL
FROM executor_assignment_claims_v5;

DROP TABLE executor_assignment_claims_v5;

CREATE UNIQUE INDEX executor_assignment_claims_one_pending
ON executor_assignment_claims((1))
WHERE resolution_kind IS NULL;

CREATE UNIQUE INDEX executor_assignment_claims_stream_sequence
ON executor_assignment_claims(claim_stream_id, claim_sequence)
WHERE claim_stream_id IS NOT NULL;

CREATE TABLE executor_claim_stream_state (
    singleton INTEGER NOT NULL PRIMARY KEY CHECK (singleton = 1),
    stream_id TEXT NOT NULL
        CHECK (length(stream_id) = 32)
        CHECK (stream_id = lower(stream_id))
        CHECK (stream_id NOT GLOB '*[^0-9a-f]*'),
    last_sequence INTEGER NOT NULL CHECK (last_sequence >= 0),
    preserved_through_sequence INTEGER NOT NULL
        CHECK (preserved_through_sequence >= 0)
        CHECK (preserved_through_sequence <= last_sequence),
    last_prepared_at TEXT,
    CHECK (
        (last_sequence = 0 AND last_prepared_at IS NULL) OR
        (last_sequence > 0 AND last_prepared_at IS NOT NULL AND
            length(last_prepared_at) > 0)
    )
) STRICT;
`

const migrationV7 = `
CREATE TABLE executor_claim_outcome_acknowledgements (
    claim_id TEXT NOT NULL PRIMARY KEY,
    acknowledgement_id TEXT NOT NULL UNIQUE
        CHECK (length(acknowledgement_id) = 64)
        CHECK (acknowledgement_id = lower(acknowledgement_id))
        CHECK (acknowledgement_id NOT GLOB '*[^0-9a-f]*'),
    request_payload BLOB NOT NULL CHECK (length(request_payload) > 0),
    request_sha256 TEXT NOT NULL
        CHECK (length(request_sha256) = 64)
        CHECK (request_sha256 = lower(request_sha256))
        CHECK (request_sha256 NOT GLOB '*[^0-9a-f]*'),
    prepared_at TEXT NOT NULL CHECK (length(prepared_at) > 0),
    receipt_id TEXT UNIQUE,
    receipt_payload BLOB,
    receipt_sha256 TEXT,
    acknowledged_at TEXT,
    CHECK (
        (receipt_id IS NULL AND receipt_payload IS NULL AND
            receipt_sha256 IS NULL AND acknowledged_at IS NULL) OR
        (receipt_id IS NOT NULL AND length(receipt_id) = 64 AND
            receipt_id = lower(receipt_id) AND
            receipt_id NOT GLOB '*[^0-9a-f]*' AND
            receipt_payload IS NOT NULL AND length(receipt_payload) > 0 AND
            receipt_sha256 IS NOT NULL AND length(receipt_sha256) = 64 AND
            receipt_sha256 = lower(receipt_sha256) AND
            receipt_sha256 NOT GLOB '*[^0-9a-f]*' AND
            acknowledged_at IS NOT NULL AND length(acknowledged_at) > 0)
    ),
    FOREIGN KEY (claim_id) REFERENCES executor_assignment_claims(claim_id)
        ON DELETE RESTRICT
) STRICT;

CREATE INDEX executor_claim_outcome_acknowledgements_pending_idx
ON executor_claim_outcome_acknowledgements(prepared_at, claim_id)
WHERE acknowledged_at IS NULL;
`

const migrationV8 = `
DROP INDEX executor_claim_outcome_acknowledgements_pending_idx;

ALTER TABLE executor_claim_outcome_acknowledgements
RENAME TO executor_claim_outcome_acknowledgements_v7;

DROP INDEX executor_assignment_claims_one_pending;
DROP INDEX executor_assignment_claims_stream_sequence;

ALTER TABLE executor_assignment_claims
RENAME TO executor_assignment_claims_v7;

CREATE TABLE executor_assignment_claims (
    claim_id TEXT NOT NULL PRIMARY KEY
        CHECK (length(claim_id) = 30)
        CHECK (substr(claim_id, 1, 6) = 'claim-')
        CHECK (substr(claim_id, 7) = lower(substr(claim_id, 7)))
        CHECK (substr(claim_id, 7) NOT GLOB '*[^0-9a-f]*'),
    holder_id TEXT NOT NULL CHECK (length(holder_id) BETWEEN 1 AND 128),
    lease_duration_ns INTEGER NOT NULL
        CHECK (lease_duration_ns BETWEEN 1000000000 AND 3600000000000),
    prepared_at TEXT NOT NULL CHECK (length(prepared_at) > 0),
    resolution_kind TEXT
        CHECK (resolution_kind IN ('assignment', 'claim_resolution', 'claim_retirement')),
    assignment_digest TEXT UNIQUE,
    resolution_payload BLOB,
    resolution_sha256 TEXT,
    resolved_at TEXT,
    claim_protocol INTEGER NOT NULL CHECK (claim_protocol IN (1, 2, 3)),
    controller_id TEXT
        CHECK (
            controller_id IS NULL OR (
                length(controller_id) = 32 AND
                controller_id = lower(controller_id) AND
                controller_id NOT GLOB '*[^0-9a-f]*'
            )
        ),
    assignment_epoch TEXT,
    claim_stream_id TEXT
        CHECK (
            claim_stream_id IS NULL OR (
                length(claim_stream_id) = 32 AND
                claim_stream_id = lower(claim_stream_id) AND
                claim_stream_id NOT GLOB '*[^0-9a-f]*'
            )
        ),
    claim_sequence INTEGER,
    CHECK (
        (resolution_kind IS NULL AND assignment_digest IS NULL AND
            resolution_payload IS NULL AND resolution_sha256 IS NULL AND
            resolved_at IS NULL) OR
        (resolution_kind = 'assignment' AND
            assignment_digest IS NOT NULL AND
            length(assignment_digest) = 71 AND
            substr(assignment_digest, 1, 7) = 'sha256:' AND
            substr(assignment_digest, 8) = lower(substr(assignment_digest, 8)) AND
            substr(assignment_digest, 8) NOT GLOB '*[^0-9a-f]*' AND
            resolution_payload IS NULL AND resolution_sha256 IS NULL AND
            resolved_at IS NOT NULL AND length(resolved_at) > 0) OR
        (resolution_kind IN ('claim_resolution', 'claim_retirement') AND
            assignment_digest IS NULL AND
            resolution_payload IS NOT NULL AND length(resolution_payload) > 0 AND
            resolution_sha256 IS NOT NULL AND length(resolution_sha256) = 64 AND
            resolution_sha256 = lower(resolution_sha256) AND
            resolution_sha256 NOT GLOB '*[^0-9a-f]*' AND
            resolved_at IS NOT NULL AND length(resolved_at) > 0)
    ),
    CHECK (
        (claim_protocol = 1 AND controller_id IS NULL AND assignment_epoch IS NULL AND
            claim_stream_id IS NULL AND claim_sequence IS NULL) OR
        (claim_protocol = 2 AND controller_id IS NOT NULL AND assignment_epoch IS NOT NULL AND
            length(assignment_epoch) = 64 AND
            assignment_epoch = lower(assignment_epoch) AND
            assignment_epoch NOT GLOB '*[^0-9a-f]*' AND
            claim_stream_id IS NULL AND claim_sequence IS NULL) OR
        (claim_protocol = 3 AND controller_id IS NOT NULL AND assignment_epoch IS NOT NULL AND
            length(assignment_epoch) = 64 AND
            assignment_epoch = lower(assignment_epoch) AND
            assignment_epoch NOT GLOB '*[^0-9a-f]*' AND
            claim_stream_id IS NOT NULL AND claim_sequence IS NOT NULL AND
            claim_sequence > 0)
    ),
    FOREIGN KEY (assignment_digest) REFERENCES executor_assignments(assignment_digest)
        ON DELETE RESTRICT
) STRICT;

INSERT INTO executor_assignment_claims (
    claim_id, holder_id, lease_duration_ns, prepared_at,
    resolution_kind, assignment_digest, resolution_payload,
    resolution_sha256, resolved_at, claim_protocol, controller_id,
    assignment_epoch, claim_stream_id, claim_sequence
)
SELECT claim_id, holder_id, lease_duration_ns, prepared_at,
       resolution_kind, assignment_digest, resolution_payload,
       resolution_sha256, resolved_at, claim_protocol, controller_id,
       assignment_epoch, claim_stream_id, claim_sequence
FROM executor_assignment_claims_v7;

CREATE UNIQUE INDEX executor_assignment_claims_one_pending
ON executor_assignment_claims((1))
WHERE resolution_kind IS NULL;

CREATE UNIQUE INDEX executor_assignment_claims_stream_sequence
ON executor_assignment_claims(claim_stream_id, claim_sequence)
WHERE claim_stream_id IS NOT NULL;

CREATE TABLE executor_claim_outcome_acknowledgements (
    claim_id TEXT NOT NULL PRIMARY KEY,
    acknowledgement_id TEXT NOT NULL UNIQUE
        CHECK (length(acknowledgement_id) = 64)
        CHECK (acknowledgement_id = lower(acknowledgement_id))
        CHECK (acknowledgement_id NOT GLOB '*[^0-9a-f]*'),
    request_payload BLOB NOT NULL CHECK (length(request_payload) > 0),
    request_sha256 TEXT NOT NULL
        CHECK (length(request_sha256) = 64)
        CHECK (request_sha256 = lower(request_sha256))
        CHECK (request_sha256 NOT GLOB '*[^0-9a-f]*'),
    prepared_at TEXT NOT NULL CHECK (length(prepared_at) > 0),
    receipt_id TEXT UNIQUE,
    receipt_payload BLOB,
    receipt_sha256 TEXT,
    acknowledged_at TEXT,
    CHECK (
        (receipt_id IS NULL AND receipt_payload IS NULL AND
            receipt_sha256 IS NULL AND acknowledged_at IS NULL) OR
        (receipt_id IS NOT NULL AND length(receipt_id) = 64 AND
            receipt_id = lower(receipt_id) AND
            receipt_id NOT GLOB '*[^0-9a-f]*' AND
            receipt_payload IS NOT NULL AND length(receipt_payload) > 0 AND
            receipt_sha256 IS NOT NULL AND length(receipt_sha256) = 64 AND
            receipt_sha256 = lower(receipt_sha256) AND
            receipt_sha256 NOT GLOB '*[^0-9a-f]*' AND
            acknowledged_at IS NOT NULL AND length(acknowledged_at) > 0)
    ),
    FOREIGN KEY (claim_id) REFERENCES executor_assignment_claims(claim_id)
        ON DELETE RESTRICT
) STRICT;

INSERT INTO executor_claim_outcome_acknowledgements (
    claim_id, acknowledgement_id, request_payload, request_sha256,
    prepared_at, receipt_id, receipt_payload, receipt_sha256, acknowledged_at
)
SELECT claim_id, acknowledgement_id, request_payload, request_sha256,
       prepared_at, receipt_id, receipt_payload, receipt_sha256, acknowledged_at
FROM executor_claim_outcome_acknowledgements_v7;

DROP TABLE executor_claim_outcome_acknowledgements_v7;
DROP TABLE executor_assignment_claims_v7;

CREATE INDEX executor_claim_outcome_acknowledgements_pending_idx
ON executor_claim_outcome_acknowledgements(prepared_at, claim_id)
WHERE acknowledged_at IS NULL;
`

const migrationV9 = `
ALTER TABLE executor_claim_outcome_acknowledgements
ADD COLUMN receipt_kind TEXT NOT NULL DEFAULT 'acknowledgement'
    CHECK (receipt_kind IN ('acknowledgement', 'retirement'))
    CHECK (receipt_kind = 'acknowledgement' OR receipt_id IS NOT NULL);
`

const migrationV10 = `
DROP INDEX executor_claim_outcome_acknowledgements_pending_idx;
ALTER TABLE executor_claim_outcome_acknowledgements
RENAME TO executor_claim_outcome_acknowledgements_v9;

CREATE TABLE executor_claim_outcome_acknowledgements (
    claim_id TEXT NOT NULL PRIMARY KEY,
    acknowledgement_id TEXT NOT NULL UNIQUE
        CHECK (length(acknowledgement_id) = 64)
        CHECK (acknowledgement_id = lower(acknowledgement_id))
        CHECK (acknowledgement_id NOT GLOB '*[^0-9a-f]*'),
    request_payload BLOB NOT NULL CHECK (length(request_payload) > 0),
    request_sha256 TEXT NOT NULL
        CHECK (length(request_sha256) = 64)
        CHECK (request_sha256 = lower(request_sha256))
        CHECK (request_sha256 NOT GLOB '*[^0-9a-f]*'),
    prepared_at TEXT NOT NULL CHECK (length(prepared_at) > 0),
    receipt_id TEXT UNIQUE,
    receipt_payload BLOB,
    receipt_sha256 TEXT,
    acknowledged_at TEXT,
    receipt_kind TEXT NOT NULL DEFAULT 'acknowledgement'
        CHECK (receipt_kind IN ('acknowledgement', 'retirement', 'unavailable_after_restore')),
    CHECK (
        (receipt_id IS NULL AND receipt_payload IS NULL AND
            receipt_sha256 IS NULL AND acknowledged_at IS NULL AND
            receipt_kind = 'acknowledgement') OR
        (receipt_id IS NOT NULL AND length(receipt_id) = 64 AND
            receipt_id = lower(receipt_id) AND
            receipt_id NOT GLOB '*[^0-9a-f]*' AND
            receipt_payload IS NOT NULL AND length(receipt_payload) > 0 AND
            receipt_sha256 IS NOT NULL AND length(receipt_sha256) = 64 AND
            receipt_sha256 = lower(receipt_sha256) AND
            receipt_sha256 NOT GLOB '*[^0-9a-f]*' AND
            acknowledged_at IS NOT NULL AND length(acknowledged_at) > 0)
    ),
    FOREIGN KEY (claim_id) REFERENCES executor_assignment_claims(claim_id)
        ON DELETE RESTRICT
) STRICT;

INSERT INTO executor_claim_outcome_acknowledgements (
    claim_id, acknowledgement_id, request_payload, request_sha256, prepared_at,
    receipt_id, receipt_payload, receipt_sha256, acknowledged_at, receipt_kind
)
SELECT claim_id, acknowledgement_id, request_payload, request_sha256, prepared_at,
       receipt_id, receipt_payload, receipt_sha256, acknowledged_at, receipt_kind
FROM executor_claim_outcome_acknowledgements_v9;
DROP TABLE executor_claim_outcome_acknowledgements_v9;

CREATE INDEX executor_claim_outcome_acknowledgements_pending_idx
ON executor_claim_outcome_acknowledgements(prepared_at, claim_id)
WHERE acknowledged_at IS NULL;
`

const migrationV11 = `
ALTER TABLE executor_startup_state RENAME TO executor_startup_state_v10;

CREATE TABLE executor_startup_state (
    singleton INTEGER NOT NULL PRIMARY KEY CHECK (singleton = 1),
    generation INTEGER NOT NULL CHECK (generation >= 0),
    session_id TEXT,
    controller_id TEXT,
    phase TEXT NOT NULL CHECK (phase IN ('idle', 'unresolved', 'reconciling', 'ready', 'supervising', 'acquiring')),
    snapshot_digest TEXT,
    assignment_count INTEGER,
    started_at TEXT,
    committed_at TEXT,
    disposition_digest TEXT,
    CHECK (
        (generation = 0 AND session_id IS NULL AND controller_id IS NULL AND
            phase = 'idle' AND
            snapshot_digest IS NULL AND assignment_count IS NULL AND
            started_at IS NULL AND committed_at IS NULL AND
            disposition_digest IS NULL) OR
        (generation > 0 AND session_id IS NULL AND controller_id IS NULL AND
            phase = 'unresolved' AND snapshot_digest IS NULL AND
            assignment_count IS NULL AND started_at IS NULL AND
            committed_at IS NULL AND disposition_digest IS NULL) OR
        (generation > 0 AND session_id IS NOT NULL AND
            length(session_id) = 32 AND
            substr(session_id, 1, 8) = 'startup-' AND
            substr(session_id, 9) = lower(substr(session_id, 9)) AND
            substr(session_id, 9) NOT GLOB '*[^0-9a-f]*' AND
            controller_id IS NOT NULL AND length(controller_id) = 32 AND
            controller_id = lower(controller_id) AND
            controller_id NOT GLOB '*[^0-9a-f]*' AND
            snapshot_digest IS NOT NULL AND
            length(snapshot_digest) = 71 AND
            substr(snapshot_digest, 1, 7) = 'sha256:' AND
            substr(snapshot_digest, 8) = lower(substr(snapshot_digest, 8)) AND
            substr(snapshot_digest, 8) NOT GLOB '*[^0-9a-f]*' AND
            assignment_count IS NOT NULL AND assignment_count >= 0 AND
            started_at IS NOT NULL AND length(started_at) > 0 AND
            ((phase = 'reconciling' AND committed_at IS NULL AND
                disposition_digest IS NULL) OR
             (phase IN ('ready', 'supervising', 'acquiring') AND committed_at IS NOT NULL AND
                length(committed_at) > 0 AND disposition_digest IS NOT NULL AND
                length(disposition_digest) = 71 AND
                substr(disposition_digest, 1, 7) = 'sha256:' AND
                substr(disposition_digest, 8) = lower(substr(disposition_digest, 8)) AND
                substr(disposition_digest, 8) NOT GLOB '*[^0-9a-f]*')))
    )
) STRICT;

INSERT INTO executor_startup_state (
    singleton, generation, session_id, controller_id, phase, snapshot_digest,
    assignment_count, started_at, committed_at, disposition_digest
)
SELECT singleton, generation, session_id, controller_id, phase, snapshot_digest,
       assignment_count, started_at, committed_at, disposition_digest
FROM executor_startup_state_v10;
DROP TABLE executor_startup_state_v10;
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
}

type journalMetadata struct {
	journalID  string
	executorID string
	schema     int
	createdAt  time.Time
}

type schemaQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func initializeOrValidateSchema(
	ctx context.Context,
	database *sql.DB,
	config Config,
	options openOptions,
) (journalMetadata, error) {
	identity, err := readSchemaIdentity(ctx, database)
	if err != nil {
		return journalMetadata{}, err
	}
	if identity.applicationID == 0 && identity.version == 0 {
		if options.existing {
			return journalMetadata{}, fmt.Errorf("%w: existing database has no journal identity", ErrWrongJournal)
		}
		empty, err := databaseIsEmpty(ctx, database)
		if err != nil {
			return journalMetadata{}, fmt.Errorf("inspect new executor journal: %w", err)
		}
		if !empty {
			return journalMetadata{}, fmt.Errorf("%w: database contains objects but has no journal identity", ErrWrongJournal)
		}
		if err := initializeSchema(ctx, database, config, options); err != nil {
			return journalMetadata{}, fmt.Errorf("initialize executor journal schema: %w", err)
		}
		identity, err = readSchemaIdentity(ctx, database)
		if err != nil {
			return journalMetadata{}, err
		}
	}
	if identity.applicationID != executorApplicationID {
		return journalMetadata{}, fmt.Errorf(
			"%w: application_id is %d, expected %d",
			ErrWrongJournal,
			identity.applicationID,
			executorApplicationID,
		)
	}
	if identity.version < oldestSchema || identity.version > currentSchema {
		return journalMetadata{}, fmt.Errorf(
			"%w: schema version is %d, supported range is %d-%d",
			ErrUnsupportedJournalSchema,
			identity.version,
			oldestSchema,
			currentSchema,
		)
	}
	metadata, err := validateSchemaMetadata(ctx, database, identity.version)
	if err != nil {
		return journalMetadata{}, err
	}
	if metadata.executorID != config.ExecutorID {
		return journalMetadata{}, fmt.Errorf(
			"%w: journal belongs to executor %q, not %q",
			ErrWrongJournal,
			metadata.executorID,
			config.ExecutorID,
		)
	}
	if identity.version < currentSchema {
		return journalMetadata{}, fmt.Errorf(
			"%w: schema version is %d, current version is %d",
			ErrJournalMigrationRequired,
			identity.version,
			currentSchema,
		)
	}
	return metadata, nil
}

type schemaIdentity struct {
	applicationID int64
	version       int
}

func readSchemaIdentity(ctx context.Context, queryer schemaQueryer) (schemaIdentity, error) {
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

func initializeSchema(
	ctx context.Context,
	database *sql.DB,
	config Config,
	options openOptions,
) error {
	return initializeSchemaThrough(ctx, database, config, options, currentSchema)
}

func initializeSchemaThrough(
	ctx context.Context,
	database *sql.DB,
	config Config,
	options openOptions,
	targetVersion int,
) error {
	if targetVersion < oldestSchema || targetVersion > currentSchema {
		return fmt.Errorf("invalid executor journal schema initialization target %d", targetVersion)
	}
	journalID, err := newJournalID(options.random)
	if err != nil {
		return err
	}
	created := options.now().UTC()
	if created.IsZero() {
		return fmt.Errorf("executor journal creation time is invalid")
	}
	createdAt := created.Format(time.RFC3339Nano)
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
			return fmt.Errorf(
				"apply executor journal migration %d (%s): %w",
				migration.version,
				migration.name,
				err,
			)
		}
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO executor_metadata (
    singleton, journal_id, executor_id, schema_version, created_at
) VALUES (1, ?, ?, ?, ?)
`, journalID, config.ExecutorID, targetVersion, createdAt); err != nil {
		return err
	}
	if targetVersion >= 6 {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO executor_claim_stream_state (
    singleton, stream_id, last_sequence, preserved_through_sequence,
    last_prepared_at
) VALUES (1, ?, 0, 0, NULL)
`, journalID); err != nil {
			return err
		}
	}
	for _, migration := range schemaMigrations {
		if migration.version > targetVersion {
			break
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO executor_schema_migrations (
    version, name, checksum, applied_at
	) VALUES (?, ?, ?, ?)
	`, migration.version, migration.name, migrationChecksum(migration.statement), createdAt); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA application_id=%d`, executorApplicationID)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version=%d`, targetVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

func validateSchemaMetadata(
	ctx context.Context,
	queryer schemaQueryer,
	version int,
) (journalMetadata, error) {
	var result journalMetadata
	var createdAt string
	if err := queryer.QueryRowContext(ctx, `
SELECT journal_id, executor_id, schema_version, created_at
FROM executor_metadata
WHERE singleton = 1
`).Scan(&result.journalID, &result.executorID, &result.schema, &createdAt); err != nil {
		return journalMetadata{}, fmt.Errorf("read executor journal metadata: %w", err)
	}
	decoded, err := hex.DecodeString(result.journalID)
	if err != nil || len(decoded) != journalIdentityBytes ||
		result.journalID != strings.ToLower(result.journalID) ||
		!executorIDPattern.MatchString(result.executorID) {
		return journalMetadata{}, fmt.Errorf("%w: invalid executor journal metadata", ErrWrongJournal)
	}
	if result.schema != version {
		return journalMetadata{}, fmt.Errorf(
			"%w: metadata version is %d, user_version is %d",
			ErrUnsupportedJournalSchema,
			result.schema,
			version,
		)
	}
	result.createdAt, err = parseCanonicalTime(createdAt)
	if err != nil {
		return journalMetadata{}, fmt.Errorf("%w: invalid journal creation time", ErrWrongJournal)
	}
	rows, err := queryer.QueryContext(ctx, `
SELECT version, name, checksum, applied_at
FROM executor_schema_migrations
	ORDER BY version
`)
	if err != nil {
		return journalMetadata{}, fmt.Errorf("read executor journal migrations: %w", err)
	}
	defer rows.Close()
	count := 0
	var previousAppliedAt time.Time
	for rows.Next() {
		count++
		var migrationVersion int
		var name, checksum, appliedAt string
		if err := rows.Scan(&migrationVersion, &name, &checksum, &appliedAt); err != nil {
			return journalMetadata{}, fmt.Errorf("scan executor journal migration: %w", err)
		}
		if count > len(schemaMigrations) {
			return journalMetadata{}, fmt.Errorf(
				"%w: unexpected migration record at version %d",
				ErrWrongJournal,
				migrationVersion,
			)
		}
		expected := schemaMigrations[count-1]
		if migrationVersion != expected.version || name != expected.name ||
			checksum != migrationChecksum(expected.statement) {
			return journalMetadata{}, fmt.Errorf(
				"%w: unexpected migration record at version %d",
				ErrWrongJournal,
				migrationVersion,
			)
		}
		if migrationVersion == 1 && appliedAt != createdAt {
			return journalMetadata{}, fmt.Errorf(
				"%w: migration time does not match journal creation time",
				ErrWrongJournal,
			)
		}
		parsedAppliedAt, err := parseCanonicalTime(appliedAt)
		if err != nil {
			return journalMetadata{}, fmt.Errorf(
				"%w: invalid migration time: %v",
				ErrWrongJournal,
				err,
			)
		}
		if count > 1 && parsedAppliedAt.Before(previousAppliedAt) {
			return journalMetadata{}, fmt.Errorf(
				"%w: migration times are not monotonic",
				ErrWrongJournal,
			)
		}
		previousAppliedAt = parsedAppliedAt
	}
	if err := rows.Err(); err != nil {
		return journalMetadata{}, fmt.Errorf("iterate executor journal migrations: %w", err)
	}
	if count != version {
		return journalMetadata{}, fmt.Errorf(
			"%w: found %d migration records for schema version %d",
			ErrWrongJournal,
			count,
			version,
		)
	}
	return result, nil
}

func newJournalID(random io.Reader) (string, error) {
	buffer := make([]byte, journalIdentityBytes)
	if _, err := io.ReadFull(random, buffer); err != nil {
		return "", fmt.Errorf("generate executor journal identity: %w", err)
	}
	return hex.EncodeToString(buffer), nil
}

func parseCanonicalTime(value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, err
	}
	if value != parsed.UTC().Format(time.RFC3339Nano) {
		return time.Time{}, fmt.Errorf("timestamp is not canonical UTC")
	}
	return parsed.UTC(), nil
}

func migrationChecksum(statement string) string {
	digest := sha256.Sum256([]byte(statement))
	return hex.EncodeToString(digest[:])
}
