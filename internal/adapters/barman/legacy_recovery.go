package barman

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/r314tive/pgdrill/internal/model"
)

const (
	legacyRecoveryInfoMaxBytes  = 256 << 10
	legacyWALArchivePrefixBytes = 16
)

// LegacyRecoveryInfo is the bounded subset of Barman's recovery metadata that
// the legacy ZIP-WAL pilot can consume without executing an operator script.
//
// Barman 2.4 writes begin_wal into .barman-recover.info. The historic
// recovery workflow groups WAL files by the first 16 characters of that
// segment and stores each group in one ZIP archive.
type LegacyRecoveryInfo struct {
	BeginWAL         string `json:"begin_wal"`
	WALArchivePrefix string `json:"wal_archive_prefix"`
}

// WALArchiveName returns the first ZIP archive required by the historic
// Barman 2.4 recovery workflow. It does not assert that the archive exists or
// that it contains every WAL segment needed by PostgreSQL recovery.
func (info LegacyRecoveryInfo) WALArchiveName() string {
	return info.WALArchivePrefix + ".zip"
}

// ReadLegacyRecoveryInfoFile reads a regular Barman recovery metadata file
// with the same bounded parser used by the guarded ZIP-WAL pilot. It does not
// execute a restore helper or inspect the derived archive.
func ReadLegacyRecoveryInfoFile(path string) (LegacyRecoveryInfo, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return LegacyRecoveryInfo{}, fmt.Errorf("barman-recover.info path is required")
	}
	before, err := os.Lstat(path)
	if err != nil {
		return LegacyRecoveryInfo{}, fmt.Errorf("lstat barman-recover.info: %w", err)
	}
	if !before.Mode().IsRegular() {
		return LegacyRecoveryInfo{}, fmt.Errorf("barman-recover.info must be a regular file")
	}

	file, err := os.Open(path)
	if err != nil {
		return LegacyRecoveryInfo{}, fmt.Errorf("open barman-recover.info: %w", err)
	}
	defer file.Close()

	after, err := file.Stat()
	if err != nil {
		return LegacyRecoveryInfo{}, fmt.Errorf("stat opened barman-recover.info: %w", err)
	}
	if !after.Mode().IsRegular() || !os.SameFile(before, after) {
		return LegacyRecoveryInfo{}, fmt.Errorf("barman-recover.info changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, legacyRecoveryInfoMaxBytes+1))
	if err != nil {
		return LegacyRecoveryInfo{}, fmt.Errorf("read barman-recover.info: %w", err)
	}
	return ParseLegacyRecoveryInfo(data)
}

// ParseLegacyRecoveryInfo parses only the begin_wal key from a Barman recovery
// information file. Unknown keys are intentionally ignored so the parser stays
// compatible with Barman metadata additions. A missing, duplicate, or invalid
// begin_wal fails closed because it would otherwise select the wrong archive.
func ParseLegacyRecoveryInfo(data []byte) (LegacyRecoveryInfo, error) {
	if len(data) > legacyRecoveryInfoMaxBytes {
		return LegacyRecoveryInfo{}, fmt.Errorf(
			"barman-recover.info exceeds maximum size %d bytes",
			legacyRecoveryInfoMaxBytes,
		)
	}
	lines, err := legacyTextLines(data, "barman-recover.info")
	if err != nil {
		return LegacyRecoveryInfo{}, err
	}

	var (
		beginWAL      string
		foundBeginWAL bool
	)
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "#") {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !found || strings.TrimSpace(key) != "begin_wal" {
			continue
		}
		if foundBeginWAL {
			return LegacyRecoveryInfo{}, fmt.Errorf("barman-recover.info contains duplicate begin_wal")
		}
		foundBeginWAL = true
		beginWAL = strings.ToUpper(strings.TrimSpace(value))
	}
	if !foundBeginWAL || beginWAL == "" {
		return LegacyRecoveryInfo{}, fmt.Errorf("barman-recover.info is missing begin_wal")
	}
	if err := (model.WALRange{StartSegment: beginWAL}).Validate(); err != nil {
		return LegacyRecoveryInfo{}, fmt.Errorf("invalid barman-recover.info begin_wal: %w", err)
	}

	return LegacyRecoveryInfo{
		BeginWAL:         beginWAL,
		WALArchivePrefix: beginWAL[:legacyWALArchivePrefixBytes],
	}, nil
}
