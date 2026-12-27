package catalog

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/r314tive/pgdrill/internal/adapterutil"
	"github.com/r314tive/pgdrill/internal/jsonutil"
	"github.com/r314tive/pgdrill/internal/model"
)

func ParseWALGBackupList(data []byte) ([]model.Backup, error) {
	var entries []backupListEntry
	if err := jsonutil.DecodeOne(data, &entries); err != nil {
		return nil, fmt.Errorf("parse wal-g backup-list json: %w", err)
	}
	if entries == nil {
		return nil, fmt.Errorf("parse wal-g backup-list json: expected array")
	}
	if len(entries) > model.MaxBackupsPerCatalog {
		return nil, fmt.Errorf(
			"parse wal-g backup-list json: backups exceed maximum count %d",
			model.MaxBackupsPerCatalog,
		)
	}

	backups := make([]model.Backup, 0, len(entries))
	for i, entry := range entries {
		backup, err := entry.toBackup()
		if err != nil {
			return nil, fmt.Errorf("parse wal-g backup-list entry %d: %w", i, err)
		}
		backups = append(backups, backup)
	}
	return backups, nil
}

type backupListEntry struct {
	StorageName           string       `json:"storage_name"`
	SystemIdentifier      stringValue  `json:"system_identifier"`
	Name                  string       `json:"name"`
	BackupName            string       `json:"backup_name"`
	LastModified          optionalTime `json:"last_modified"`
	Modified              optionalTime `json:"modified"`
	Time                  optionalTime `json:"time"`
	WALSegmentBackupStart string       `json:"wal_segment_backup_start"`
	WALFileName           string       `json:"wal_file_name"`
	StartTime             optionalTime `json:"start_time"`
	FinishTime            optionalTime `json:"finish_time"`
	Hostname              string       `json:"hostname"`
	DataDir               string       `json:"data_dir"`
	PGVersion             stringValue  `json:"pg_version"`
	PostgresVersion       stringValue  `json:"postgres_version"`
	StartLSN              stringValue  `json:"start_lsn"`
	FinishLSN             stringValue  `json:"finish_lsn"`
	IsPermanent           bool         `json:"is_permanent"`
	UserData              any          `json:"user_data"`
}

func (e backupListEntry) toBackup() (model.Backup, error) {
	if e.StorageName != "" && e.StorageName != "default" {
		return model.Backup{}, fmt.Errorf("additional WAL-G storage is not supported")
	}
	if err := e.validateAliases(); err != nil {
		return model.Backup{}, err
	}
	name := adapterutil.FirstNonEmpty(e.Name, e.BackupName)
	walSegment := adapterutil.FirstNonEmpty(e.WALSegmentBackupStart, e.WALFileName)
	if name == "" {
		return model.Backup{}, fmt.Errorf("missing backup name")
	}
	startLSN, err := normalizeWALLSN(e.StartLSN.Value)
	if err != nil {
		return model.Backup{}, fmt.Errorf("start_lsn: %w", err)
	}
	finishLSN, err := normalizeWALLSN(e.FinishLSN.Value)
	if err != nil {
		return model.Backup{}, fmt.Errorf("finish_lsn: %w", err)
	}

	metadata := map[string]string{}
	if e.UserData != nil {
		metadata["has_user_data"] = "true"
	}

	return model.Backup{
		SystemIdentifier: e.SystemIdentifier.Value,
		ID:               model.ProviderScopedID(model.ProviderWALG, name),
		Provider:         model.ProviderWALG,
		ProviderID:       name,
		Kind:             inferWALGKind(name),
		Status:           model.BackupStatusAvailable,
		StartedAt:        e.StartTime.ptr(),
		FinishedAt:       e.FinishTime.ptr(),
		LastModifiedAt:   firstTime(e.LastModified, e.Modified, e.Time).ptr(),
		WALRange: model.WALRange{
			StartSegment: walSegment,
			StartLSN:     startLSN,
			EndLSN:       finishLSN,
			Timeline:     walSegmentTimeline(walSegment),
		},
		PostgreSQLVersion: adapterutil.FirstNonEmpty(e.PGVersion.Value, e.PostgresVersion.Value),
		DataDirectory:     e.DataDir,
		Hostname:          e.Hostname,
		Permanent:         e.IsPermanent,
		Metadata:          adapterutil.StringMapOrNil(metadata),
	}, nil
}

func (e backupListEntry) validateAliases() error {
	if e.Name != "" && e.BackupName != "" && e.Name != e.BackupName {
		return fmt.Errorf(`backup name aliases "name" and "backup_name" conflict`)
	}
	if e.WALSegmentBackupStart != "" &&
		e.WALFileName != "" &&
		e.WALSegmentBackupStart != e.WALFileName {
		return fmt.Errorf(
			`WAL segment aliases "wal_segment_backup_start" and "wal_file_name" conflict`,
		)
	}
	times := []struct {
		key   string
		value optionalTime
	}{
		{key: "last_modified", value: e.LastModified},
		{key: "modified", value: e.Modified},
		{key: "time", value: e.Time},
	}
	var selected *struct {
		key   string
		value optionalTime
	}
	for index := range times {
		if !times[index].value.Valid {
			continue
		}
		if selected != nil && !selected.value.Time.Equal(times[index].value.Time) {
			return fmt.Errorf(
				`last modified time aliases %q and %q conflict`,
				selected.key,
				times[index].key,
			)
		}
		if selected == nil {
			selected = &times[index]
		}
	}
	if e.PGVersion.Valid &&
		e.PostgresVersion.Valid &&
		e.PGVersion.Value != e.PostgresVersion.Value {
		return fmt.Errorf(
			`PostgreSQL version aliases "pg_version" and "postgres_version" conflict`,
		)
	}
	return nil
}

func normalizeWALLSN(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if high, low, ok := strings.Cut(value, "/"); ok {
		if high == "" || low == "" || strings.Contains(low, "/") {
			return "", fmt.Errorf("value %q is not PostgreSQL X/Y notation", value)
		}
		highValue, err := strconv.ParseUint(high, 16, 32)
		if err != nil {
			return "", fmt.Errorf("value %q is not PostgreSQL X/Y notation: %w", value, err)
		}
		lowValue, err := strconv.ParseUint(low, 16, 32)
		if err != nil {
			return "", fmt.Errorf("value %q is not PostgreSQL X/Y notation: %w", value, err)
		}
		return fmt.Sprintf("%X/%X", highValue, lowValue), nil
	}

	location, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return "", fmt.Errorf("value %q is neither an unsigned WAL location nor PostgreSQL X/Y notation: %w", value, err)
	}
	return fmt.Sprintf("%X/%X", location>>32, location&0xffffffff), nil
}

func walSegmentTimeline(segment string) string {
	segment = strings.TrimSpace(segment)
	if len(segment) != 24 {
		return ""
	}
	for offset := 0; offset < len(segment); offset += 8 {
		if _, err := strconv.ParseUint(segment[offset:offset+8], 16, 32); err != nil {
			return ""
		}
	}
	timeline, err := strconv.ParseUint(segment[:8], 16, 32)
	if err != nil || timeline == 0 {
		return ""
	}
	return strconv.FormatUint(timeline, 10)
}

func inferWALGKind(name string) model.BackupKind {
	if strings.Contains(name, "_D_") {
		return model.BackupKindDelta
	}
	if strings.HasPrefix(name, "base_") {
		return model.BackupKindFull
	}
	return model.BackupKindUnknown
}

type optionalTime struct {
	Time  time.Time
	Valid bool
}

func (t *optionalTime) UnmarshalJSON(data []byte) error {
	raw := strings.TrimSpace(string(data))
	if raw == "" || raw == "null" || raw == `""` {
		return nil
	}

	var text string
	if err := json.Unmarshal(data, &text); err != nil {
		return err
	}
	parsed, err := parseTime(text)
	if err != nil {
		return err
	}
	t.Time = parsed
	t.Valid = true
	return nil
}

func (t optionalTime) ptr() *time.Time {
	if !t.Valid {
		return nil
	}
	value := t.Time
	return &value
}

type stringValue struct {
	Value string
	Valid bool
}

func (v *stringValue) UnmarshalJSON(data []byte) error {
	raw := strings.TrimSpace(string(data))
	if raw == "" || raw == "null" {
		return nil
	}

	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		v.Value = text
		v.Valid = true
		return nil
	}

	var number json.Number
	if err := json.Unmarshal(data, &number); err == nil {
		v.Value = number.String()
		v.Valid = true
		return nil
	}

	var boolean bool
	if err := json.Unmarshal(data, &boolean); err == nil {
		if boolean {
			v.Value = "true"
		} else {
			v.Value = "false"
		}
		v.Valid = true
		return nil
	}
	return fmt.Errorf("unsupported json scalar %s", raw)
}

func parseTime(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05",
		"Monday, 02-Jan-06 15:04:05 MST",
	} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported time format %q", value)
}

func firstTime(values ...optionalTime) optionalTime {
	for _, value := range values {
		if value.Valid {
			return value
		}
	}
	return optionalTime{}
}
