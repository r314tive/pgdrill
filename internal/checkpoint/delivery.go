package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/r314tive/pgdrill/internal/durablefs"
	"github.com/r314tive/pgdrill/internal/filelock"
	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/report"
)

// Only the execution cursor selects a candidate. A cancellation can supersede
// a staged success before the decision, so never select by directory order.
type reportKey struct {
	id     model.AttemptIdentity
	digest string
}

func reportAttempt(r model.DrillResult) model.AttemptIdentity {
	return model.AttemptIdentity{RunID: r.ID, AttemptID: r.AttemptID, SpecDigest: r.SpecDigest}
}

func candidateKey(ctx context.Context, c report.Candidate) (reportKey, error) {
	if !c.Valid() || c.SchemaVersion() != model.CurrentReportSchemaVersion {
		return reportKey{}, errors.New("staging requires a valid current report schema")
	}
	key := reportKey{c.Attempt(), c.Identity().Digest}
	return key, key.validate(ctx)
}

func (key reportKey) validate(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !model.IsSHA256Digest(key.digest) {
		return errors.New("invalid staged report digest")
	}
	return key.id.Validate()
}

func (key reportKey) decode(payload []byte) (model.DrillResult, error) {
	r, err := report.DecodeDecision(payload, key.digest)
	if err != nil {
		return model.DrillResult{}, fmt.Errorf("staged report: %w", err)
	}
	if reportAttempt(r) != key.id {
		return model.DrillResult{}, errors.New("staged report attempt mismatch")
	}
	return r, nil
}

// A live decision selects the exact immutable writer output. Compare the
// stored bytes under the cursor lock without decoding and re-encoding them.
// Recovery still decodes its input against the committed digest.
func checkDecisionCandidate(next model.Execution, c report.Candidate, payload []byte) error {
	if !c.Valid() || c.SchemaVersion() != model.CurrentReportSchemaVersion {
		return errors.New("new decision requires a valid current report schema")
	}
	if c.Attempt() != next.Identity || c.Identity().Digest != next.ReportDigest || c.Identity().SizeBytes != next.ReportSizeBytes {
		return errors.New("report identity mismatch")
	}
	if c.Mode() != next.Mode || c.Status() != next.Status {
		return errors.New("report mode or status mismatch")
	}
	if payload == nil {
		return os.ErrNotExist
	}
	if !c.Matches(payload) {
		return errors.New("staged bytes differ from decision candidate")
	}
	return nil
}

func (s *MemoryStore) StageReport(ctx context.Context, c report.Candidate) error {
	if s == nil {
		return errors.New("memory checkpoint store is required")
	}
	key, err := candidateKey(ctx, c)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.owners.Load(key.id); !ok {
		return errors.New("attempt owner required to stage report")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.reports == nil {
		s.reports = make(map[reportKey][]byte)
	}
	if existing, ok := s.reports[key]; ok {
		if !c.Matches(existing) {
			return errors.New("conflicting staged report")
		}
		return nil
	}
	s.reports[key] = c.Bytes()
	return nil
}

func (s *MemoryStore) StagedReport(ctx context.Context, id model.AttemptIdentity, digest string) (model.DrillResult, error) {
	if s == nil {
		return model.DrillResult{}, errors.New("memory checkpoint store is required")
	}
	key := reportKey{id, digest}
	if err := key.validate(ctx); err != nil {
		return model.DrillResult{}, err
	}
	s.mu.RLock()
	payload, ok := s.reports[key]
	s.mu.RUnlock()
	if !ok {
		return model.DrillResult{}, fmt.Errorf("staged report: %w", os.ErrNotExist)
	}
	return key.decode(payload)
}

func (key reportKey) path(root string) string {
	return filepath.Join(root, attemptDirectoryName(key.id)+".delivery", strings.TrimPrefix(key.digest, "sha256:")+".json")
}

// StageReport is called under the lifecycle owner. Serialize temporary-file
// recovery with the journal writer lock, leaving immutable reads lock-free.
func (s DirectoryStore) StageReport(ctx context.Context, c report.Candidate) error {
	key, err := candidateKey(ctx, c)
	if err != nil {
		return err
	}
	if strings.TrimSpace(s.Path) == "" {
		return errors.New("checkpoint store path is required")
	}
	if err := ensureRealCheckpointDirectory(s.ownerPath(key.id)); err != nil {
		return err
	}
	path := key.path(s.Path)
	dir := filepath.Dir(path)
	return s.withAttemptLock(ctx, key.id, filelock.Exclusive, func(string) error {
		if err := durablefs.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := ensureRealCheckpointDirectory(dir); err != nil {
			return err
		}
		return publishCandidate(ctx, path, c)
	})
}

func publishCandidate(ctx context.Context, path string, c report.Candidate) (err error) {
	dir := filepath.Dir(path)
	// A crash before or after link can leave this one name. Never truncate
	// it as it may still be a hard link to an immutable candidate.
	tmp := filepath.Join(dir, "report.pending")
	if info, e := os.Lstat(tmp); e == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > report.MaxJSONBytes {
			return errors.New("unsafe pending report")
		}
		if err := os.Remove(tmp); err != nil {
			return err
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	existing, found, err := readBoundedRecord(path, report.MaxJSONBytes)
	if err != nil {
		return err
	}
	if found {
		if !c.Matches(existing) {
			return errors.New("conflicting staged report")
		}
		return durablefs.SyncDirectory(dir)
	}
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, durablefs.Remove(tmp)) }()
	if _, err = c.WriteTo(f); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Link cannot replace an existing destination. The deferred Remove syncs
	// the directory, covering both the new link and the temporary unlink.
	return os.Link(tmp, path)
}

func (s DirectoryStore) StagedReport(ctx context.Context, id model.AttemptIdentity, digest string) (model.DrillResult, error) {
	key := reportKey{id, digest}
	if err := key.validate(ctx); err != nil {
		return model.DrillResult{}, err
	}
	payload, err := s.readCandidate(key)
	if err != nil {
		return model.DrillResult{}, err
	}
	return key.decode(payload)
}

// StagedCandidate independently verifies the stored representation against
// the decision digest and checks the attempt before returning immutable bytes.
func (s DirectoryStore) StagedCandidate(ctx context.Context, id model.AttemptIdentity, digest string) (report.Candidate, error) {
	key := reportKey{id, digest}
	if err := key.validate(ctx); err != nil {
		return report.Candidate{}, err
	}
	payload, err := s.readCandidate(key)
	if err != nil {
		return report.Candidate{}, err
	}
	c, err := report.DecodeCandidate(payload, digest)
	if err != nil {
		return report.Candidate{}, fmt.Errorf("staged report: %w", err)
	}
	if c.Attempt() != id {
		return report.Candidate{}, errors.New("staged report attempt mismatch")
	}
	return c, nil
}

func (s DirectoryStore) readCandidate(key reportKey) ([]byte, error) {
	if strings.TrimSpace(s.Path) == "" {
		return nil, errors.New("checkpoint store path is required")
	}
	path := key.path(s.Path)
	for _, dir := range []string{filepath.Clean(s.Path), filepath.Dir(path)} {
		if err := ensureRealCheckpointDirectory(dir); err != nil {
			return nil, err
		}
	}
	payload, found, err := readBoundedRecord(path, report.MaxJSONBytes)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("staged report: %w", os.ErrNotExist)
	}
	return payload, nil
}

// CheckProjection rejects an existing public name for the private inode.
// The caller has already checked that the projection is a regular file.
func (s DirectoryStore) CheckProjection(ctx context.Context, id model.AttemptIdentity, digest, path string) error {
	key := reportKey{id, digest}
	if err := key.validate(ctx); err != nil {
		return err
	}
	source, err := os.Lstat(key.path(s.Path))
	if err != nil {
		return err
	}
	dest, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !source.Mode().IsRegular() || !dest.Mode().IsRegular() || os.SameFile(source, dest) {
		return errors.New("public report must be independent of staged report")
	}
	return nil
}
