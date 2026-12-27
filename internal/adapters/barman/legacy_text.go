package barman

import (
	"bytes"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/r314tive/pgdrill/internal/model"
)

const legacyTextLineLimit = 64 << 10

const legacyCompletionTimeLayout = "Mon Jan _2 15:04:05 2006"

func ParseLegacyBackupList(data []byte, expectedServer, listTimeZone string) ([]model.Backup, error) {
	lines, err := legacyTextLines(data, "barman list-backup")
	if err != nil {
		return nil, err
	}
	if len(lines) > model.MaxBackupsPerCatalog {
		return nil, fmt.Errorf("barman list-backup entries exceed maximum count %d", model.MaxBackupsPerCatalog)
	}

	location, err := time.LoadLocation(strings.TrimSpace(listTimeZone))
	if err != nil {
		return nil, fmt.Errorf("load barman list time zone %q: %w", listTimeZone, err)
	}

	backups := make([]model.Backup, 0, len(lines))
	seen := make(map[string]struct{}, len(lines))
	for index, line := range lines {
		backup, err := parseLegacyBackupLine(line, expectedServer, location)
		if err != nil {
			return nil, fmt.Errorf("parse barman list-backup entry %d: %w", index, err)
		}
		if _, exists := seen[backup.ProviderID]; exists {
			return nil, fmt.Errorf("parse barman list-backup entry %d: duplicate backup %q", index, backup.ProviderID)
		}
		seen[backup.ProviderID] = struct{}{}
		backups = append(backups, backup)
	}
	return backups, nil
}

func parseLegacyBackupLine(line, expectedServer string, location *time.Location) (model.Backup, error) {
	identityField, details, found := strings.Cut(line, " - ")
	if !found {
		return model.Backup{}, fmt.Errorf("expected identity and backup details")
	}

	identity := strings.Fields(identityField)
	if len(identity) != 2 {
		return model.Backup{}, fmt.Errorf("expected server and backup id")
	}
	server, backupID := identity[0], identity[1]
	if expectedServer != "" && server != expectedServer {
		return model.Backup{}, fmt.Errorf("server %q does not match requested server %q", server, expectedServer)
	}
	if err := model.ValidateIdentity("barman server", server); err != nil {
		return model.Backup{}, err
	}
	if err := model.ValidateIdentity("barman backup id", backupID); err != nil {
		return model.Backup{}, err
	}

	providerID := server + "/" + backupID
	backup := model.Backup{
		ID:          model.ProviderScopedID(model.ProviderBarman, providerID),
		Provider:    model.ProviderBarman,
		ProviderID:  providerID,
		ClusterName: server,
		Kind:        model.BackupKindUnknown,
		Metadata:    map[string]string{},
	}

	details = strings.TrimSpace(details)
	switch details {
	case "EMPTY", "STARTED", "FAILED":
		backup.Status = mapBarmanStatus(details)
		backup.Metadata["barman_status"] = details
		return backup, nil
	case "DONE":
		return model.Backup{}, fmt.Errorf("DONE backup is missing completion time and size fields")
	}

	completionTime, sizes, found := strings.Cut(details, " - Size: ")
	if !found {
		return model.Backup{}, fmt.Errorf("expected a Barman 2.4 status or completion time and size fields")
	}
	size, walField, found := strings.Cut(sizes, " - WAL Size: ")
	if !found {
		return model.Backup{}, fmt.Errorf("missing WAL size field")
	}
	size = strings.TrimSpace(size)
	if err := validateLegacyPrettySize(size, "backup size"); err != nil {
		return model.Backup{}, err
	}

	finishedAt, err := parseLegacyCompletionTime(completionTime, location)
	if err != nil {
		return model.Backup{}, err
	}

	walSize, tablespaces, retentionStatus, err := splitLegacyWALField(walField)
	if err != nil {
		return model.Backup{}, err
	}
	backup.Metadata = map[string]string{
		"barman_status": "DONE",
		"size":          size,
		"wal_size":      walSize,
	}
	if tablespaces != "" {
		backup.Metadata["tablespaces"] = tablespaces
	}
	if retentionStatus != "" {
		backup.Metadata["retention_policy_status"] = retentionStatus
	}
	backup.Status = model.BackupStatusAvailable
	backup.FinishedAt = &finishedAt
	return backup, nil
}

func parseLegacyCompletionTime(value string, location *time.Location) (time.Time, error) {
	value = strings.TrimSpace(value)
	parsed, err := time.ParseInLocation(legacyCompletionTimeLayout, value, location)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse completion time %q: %w", value, err)
	}
	if roundTrip := parsed.In(location).Format(legacyCompletionTimeLayout); roundTrip != value {
		return time.Time{}, fmt.Errorf(
			"parse completion time %q: local time does not exist in zone %q",
			value,
			location,
		)
	}

	_, parsedOffset := parsed.In(location).Zone()
	for _, distance := range []time.Duration{-7 * 24 * time.Hour, 7 * 24 * time.Hour} {
		_, nearbyOffset := parsed.Add(distance).In(location).Zone()
		if nearbyOffset == parsedOffset {
			continue
		}
		alternative := parsed.Add(time.Duration(parsedOffset-nearbyOffset) * time.Second)
		if !alternative.Equal(parsed) && alternative.In(location).Format(legacyCompletionTimeLayout) == value {
			return time.Time{}, fmt.Errorf(
				"parse completion time %q: local time is ambiguous in zone %q",
				value,
				location,
			)
		}
	}
	return parsed.UTC(), nil
}

func splitLegacyWALField(value string) (string, string, string, error) {
	value = strings.TrimSpace(value)
	retentionStatus := ""
	for _, status := range []string{"OBSOLETE*", "OBSOLETE", "VALID", "-"} {
		if withoutStatus, found := strings.CutSuffix(value, " - "+status); found {
			value = strings.TrimSpace(withoutStatus)
			retentionStatus = status
			break
		}
	}

	const marker = " (tablespaces: "
	index := strings.Index(value, marker)
	if index < 0 {
		if err := validateLegacyPrettySize(value, "WAL size"); err != nil {
			return "", "", "", err
		}
		return value, "", retentionStatus, nil
	}
	if !strings.HasSuffix(value, ")") {
		return "", "", "", fmt.Errorf("malformed tablespace summary")
	}
	walSize := strings.TrimSpace(value[:index])
	tablespaces := strings.TrimSpace(value[index+len(marker) : len(value)-1])
	if tablespaces == "" {
		return "", "", "", fmt.Errorf("malformed tablespace summary")
	}
	if err := validateLegacyPrettySize(walSize, "WAL size"); err != nil {
		return "", "", "", err
	}
	return walSize, tablespaces, retentionStatus, nil
}

func validateLegacyPrettySize(value, name string) error {
	fields := strings.Fields(value)
	if len(fields) != 2 {
		return fmt.Errorf("invalid %s %q", name, value)
	}
	unit := fields[1]
	validUnit := unit == "B"
	if !validUnit && len(unit) == 3 && unit[1:] == "iB" {
		validUnit = strings.ContainsRune("KMGTPEZY", rune(unit[0]))
	}
	if !validUnit {
		return fmt.Errorf("invalid %s unit %q", name, unit)
	}

	number := fields[0]
	digits, decimalPoints := 0, 0
	for index := 0; index < len(number); index++ {
		switch {
		case number[index] >= '0' && number[index] <= '9':
			digits++
		case number[index] == '.':
			decimalPoints++
		default:
			return fmt.Errorf("invalid %s value %q", name, number)
		}
	}
	if digits == 0 || decimalPoints > 1 || strings.HasPrefix(number, ".") || strings.HasSuffix(number, ".") {
		return fmt.Errorf("invalid %s value %q", name, number)
	}
	if unit == "B" && decimalPoints != 0 {
		return fmt.Errorf("invalid %s value %q for byte unit", name, number)
	}
	return nil
}

func legacyShowBackupAttributes(data []byte) (map[string]string, error) {
	lines, err := legacyTextLines(data, "barman show-backup")
	if err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("barman show-backup produced no text output")
	}

	header := strings.TrimSpace(lines[0])
	if !strings.HasPrefix(header, "Backup ") || !strings.HasSuffix(header, ":") {
		return nil, fmt.Errorf("barman show-backup is missing the backup header")
	}
	backupID := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(header, "Backup "), ":"))
	if err := model.ValidateIdentity("barman backup id", backupID); err != nil {
		return nil, err
	}

	attributes := map[string]string{
		"operation": "barman-show-backup",
		"backup_id": backupID,
	}
	section := "summary"
	for _, rawLine := range lines[1:] {
		line := strings.TrimSpace(rawLine)
		switch line {
		case "Tablespaces:":
			section = "tablespaces"
			continue
		case "Base backup information:":
			section = "base"
			continue
		case "WAL information:":
			section = "wal"
			continue
		case "Catalog information:":
			section = "catalog"
			continue
		}

		label, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		attribute := legacyShowAttribute(section, strings.TrimSpace(label))
		if attribute == "" {
			continue
		}
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, fmt.Errorf("barman show-backup field %q is empty", strings.TrimSpace(label))
		}
		if previous, exists := attributes[attribute]; exists {
			return nil, fmt.Errorf("barman show-backup field %q is duplicated with values %q and %q", attribute, previous, value)
		}
		attributes[attribute] = value
	}

	for _, required := range []string{"server", "status"} {
		if strings.TrimSpace(attributes[required]) == "" {
			return nil, fmt.Errorf("barman show-backup is missing %s", required)
		}
	}
	if err := validateLegacyShowWALAttributes(attributes); err != nil {
		return nil, err
	}
	return attributes, nil
}

func validateLegacyShowWALAttributes(attributes map[string]string) error {
	walRange := model.WALRange{
		StartSegment: strings.ToUpper(attributes["begin_wal"]),
		EndSegment:   strings.ToUpper(attributes["end_wal"]),
		StartLSN:     attributes["begin_lsn"],
		EndLSN:       attributes["end_lsn"],
		Timeline:     attributes["timeline"],
	}
	if err := walRange.Validate(); err != nil {
		return fmt.Errorf("invalid barman show-backup WAL metadata: %w", err)
	}
	return nil
}

func legacyShowAttribute(section, label string) string {
	switch section + "/" + label {
	case "summary/Server Name":
		return "server"
	case "summary/Status":
		return "status"
	case "summary/PostgreSQL Version":
		return "postgres_version"
	case "summary/PGDATA directory":
		return "data_directory"
	case "base/Timeline":
		return "timeline"
	case "base/Begin WAL":
		return "begin_wal"
	case "base/End WAL":
		return "end_wal"
	case "base/Begin time":
		return "begin_time"
	case "base/End time":
		return "end_time"
	case "base/Begin LSN":
		return "begin_lsn"
	case "base/End LSN":
		return "end_lsn"
	case "wal/Last available":
		return "last_available_wal"
	case "catalog/Retention Policy":
		return "retention_policy_status"
	case "catalog/Previous Backup":
		return "previous_backup"
	case "catalog/Next Backup":
		return "next_backup"
	default:
		return ""
	}
}

func legacyTextLines(data []byte, commandName string) ([]string, error) {
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("%s output is not valid UTF-8", commandName)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, fmt.Errorf("%s output contains NUL", commandName)
	}

	rawLines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	lines := make([]string, 0, len(rawLines))
	for index, line := range rawLines {
		if len(line) > legacyTextLineLimit {
			return nil, fmt.Errorf("%s output line %d exceeds %d bytes", commandName, index, legacyTextLineLimit)
		}
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines, nil
}
