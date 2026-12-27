package model

import (
	"maps"
	"slices"
)

// These values cross adapter boundaries. Each receiver may retain its own
// copy. Copy in memory to keep fields omitted from JSON (file contents,
// redaction lists) and time values intact.
func copyValue[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func (b Backup) Clone() Backup {
	b.StartedAt = copyValue(b.StartedAt)
	b.FinishedAt = copyValue(b.FinishedAt)
	b.LastModifiedAt = copyValue(b.LastModifiedAt)
	b.Metadata = maps.Clone(b.Metadata)
	return b
}

func (c BackupCatalog) Clone() BackupCatalog {
	c.Backups = slices.Clone(c.Backups)
	for i, b := range c.Backups {
		c.Backups[i] = b.Clone()
	}
	c.Evidence = CloneEvidence(c.Evidence)
	return c
}

func CloneEvidence(records []EvidenceRecord) []EvidenceRecord {
	records = slices.Clone(records)
	for i := range records {
		r := &records[i]
		r.Attributes = maps.Clone(r.Attributes)
		r.ArtifactIDs = slices.Clone(r.ArtifactIDs)
		r.Command = copyValue(r.Command)
		if cmd := r.Command; cmd != nil {
			cmd.Args = slices.Clone(cmd.Args)
			cmd.Env = maps.Clone(cmd.Env)
		}
	}
	return records
}

func (t RecoveryTarget) Clone() RecoveryTarget {
	t.Inclusive = copyValue(t.Inclusive)
	return t
}

func (t TargetSpec) Clone() TargetSpec {
	t.Labels = maps.Clone(t.Labels)
	return t
}

func (s RestoreStep) Clone() RestoreStep {
	s.Command = copyValue(s.Command)
	if cmd := s.Command; cmd != nil {
		cmd.Args = slices.Clone(cmd.Args)
		cmd.Env = maps.Clone(cmd.Env)
		cmd.Redactions = slices.Clone(cmd.Redactions)
	}
	s.Files = slices.Clone(s.Files)
	s.Inputs = maps.Clone(s.Inputs)
	s.Outputs = maps.Clone(s.Outputs)
	return s
}

func (p RestorePlan) Clone() RestorePlan {
	p.Target = p.Target.Clone()
	p.RecoveryTarget = p.RecoveryTarget.Clone()
	p.Steps = slices.Clone(p.Steps)
	for i, step := range p.Steps {
		p.Steps[i] = step.Clone()
	}
	p.Runtime.Environment = maps.Clone(p.Runtime.Environment)
	p.Evidence = CloneEvidence(p.Evidence)
	return p
}

func (a AttemptContext) Clone() AttemptContext {
	a.Target = a.Target.Clone()
	a.RecoveryTarget = a.RecoveryTarget.Clone()
	return a
}

func (r CheckReport) Clone() CheckReport {
	r.Checks = slices.Clone(r.Checks)
	for i := range r.Checks {
		c := &r.Checks[i]
		c.Attributes = maps.Clone(c.Attributes)
		c.EvidenceIDs = slices.Clone(c.EvidenceIDs)
	}
	r.Artifacts = slices.Clone(r.Artifacts)
	r.Evidence = CloneEvidence(r.Evidence)
	return r
}

func (r OperationReconciliation) Clone() OperationReconciliation {
	r.Postgres = copyValue(r.Postgres)
	r.Report = r.Report.Clone()
	r.Evidence = CloneEvidence(r.Evidence)
	return r
}
