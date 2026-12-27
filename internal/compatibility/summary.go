package compatibility

import (
	"fmt"
	"sort"
	"strings"
)

const (
	SummaryStartMarker = "<!-- compatibility-summary:start -->"
	SummaryEndMarker   = "<!-- compatibility-summary:end -->"
)

type FieldSummary struct {
	Component              Component
	Implementation         string
	ImplementationVersions []string
	PostgreSQLVersions     []string
	Platforms              []string
	RecoveryTargets        []string
	FieldPoints            int
	LastObservedAt         string
}

func (m Matrix) FieldSummaries() ([]FieldSummary, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}

	type accumulator struct {
		summary                FieldSummary
		implementationVersions map[string]struct{}
		postgresqlVersions     map[string]struct{}
		platforms              map[string]struct{}
		recoveryTargets        map[string]struct{}
	}
	byImplementation := make(map[string]*accumulator)
	for _, entry := range m.Entries {
		if entry.EvidenceLevel != EvidenceLevelField {
			continue
		}
		key := string(entry.Component) + "\x00" + entry.Implementation
		current := byImplementation[key]
		if current == nil {
			current = &accumulator{
				summary: FieldSummary{
					Component:      entry.Component,
					Implementation: entry.Implementation,
				},
				implementationVersions: make(map[string]struct{}),
				postgresqlVersions:     make(map[string]struct{}),
				platforms:              make(map[string]struct{}),
				recoveryTargets:        make(map[string]struct{}),
			}
			byImplementation[key] = current
		}
		current.summary.FieldPoints++
		if entry.ObservedAt > current.summary.LastObservedAt {
			current.summary.LastObservedAt = entry.ObservedAt
		}
		addStrings(current.implementationVersions, entry.ImplementationVersions)
		addStrings(current.postgresqlVersions, entry.PostgreSQLVersions)
		addStrings(current.platforms, entry.Platforms)
		for _, target := range entry.RecoveryTargets {
			current.recoveryTargets[string(target)] = struct{}{}
		}
	}
	if len(byImplementation) == 0 {
		return nil, fmt.Errorf("compatibility matrix has no field evidence")
	}

	summaries := make([]FieldSummary, 0, len(byImplementation))
	for _, current := range byImplementation {
		current.summary.ImplementationVersions = sortedVersions(current.implementationVersions)
		current.summary.PostgreSQLVersions = sortedVersions(current.postgresqlVersions)
		current.summary.Platforms = sortedKeys(current.platforms)
		current.summary.RecoveryTargets = sortedRecoveryTargets(current.recoveryTargets)
		summaries = append(summaries, current.summary)
	}
	sort.Slice(summaries, func(i, j int) bool {
		left, right := summaryRank(summaries[i]), summaryRank(summaries[j])
		if left != right {
			return left < right
		}
		if summaries[i].Component != summaries[j].Component {
			return summaries[i].Component < summaries[j].Component
		}
		return summaries[i].Implementation < summaries[j].Implementation
	})
	return summaries, nil
}

func RenderFieldSummaryMarkdown(matrix Matrix) (string, error) {
	summaries, err := matrix.FieldSummaries()
	if err != nil {
		return "", err
	}

	var output strings.Builder
	output.WriteString(SummaryStartMarker)
	output.WriteByte('\n')
	output.WriteString("| Adapter or target | Exact implementation versions | Exact PostgreSQL versions | Platforms | Recovery targets | Field points | Last observed |\n")
	output.WriteString("| --- | --- | --- | --- | --- | ---: | --- |\n")
	for _, summary := range summaries {
		fmt.Fprintf(
			&output,
			"| %s | %s | %s | %s | %s | %d | %s |\n",
			markdownCellText(summaryDisplayName(summary)),
			markdownCodeList(summary.ImplementationVersions),
			markdownCodeList(summary.PostgreSQLVersions),
			markdownCodeList(summary.Platforms),
			markdownCodeList(summary.RecoveryTargets),
			summary.FieldPoints,
			summary.LastObservedAt,
		)
	}
	output.WriteString(SummaryEndMarker)
	return output.String(), nil
}

func ReplaceFieldSummaryMarkdown(document, rendered string) (string, error) {
	if strings.Count(document, SummaryStartMarker) != 1 || strings.Count(document, SummaryEndMarker) != 1 {
		return "", fmt.Errorf("document must contain exactly one compatibility summary marker pair")
	}
	start := strings.Index(document, SummaryStartMarker)
	end := strings.Index(document, SummaryEndMarker)
	if start > end {
		return "", fmt.Errorf("compatibility summary end marker appears before start marker")
	}
	end += len(SummaryEndMarker)
	return document[:start] + strings.TrimSpace(rendered) + document[end:], nil
}

func addStrings(destination map[string]struct{}, values []string) {
	for _, value := range values {
		destination[value] = struct{}{}
	}
}

func sortedKeys(values map[string]struct{}) []string {
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func sortedVersions(values map[string]struct{}) []string {
	result := sortedKeys(values)
	sort.SliceStable(result, func(i, j int) bool {
		return compareNaturalVersion(result[i], result[j]) < 0
	})
	return result
}

func sortedRecoveryTargets(values map[string]struct{}) []string {
	result := sortedKeys(values)
	sort.SliceStable(result, func(i, j int) bool {
		left, right := recoveryTargetRank(result[i]), recoveryTargetRank(result[j])
		if left != right {
			return left < right
		}
		return result[i] < result[j]
	})
	return result
}

func recoveryTargetRank(value string) int {
	switch value {
	case "latest":
		return 0
	case "immediate":
		return 1
	case "timestamp":
		return 2
	case "lsn":
		return 3
	case "xid":
		return 4
	case "restore_point":
		return 5
	default:
		return 100
	}
}

func summaryRank(summary FieldSummary) int {
	key := string(summary.Component) + "/" + summary.Implementation
	switch key {
	case "provider/wal-g":
		return 0
	case "provider/barman":
		return 1
	case "provider/pgbackrest":
		return 2
	case "provider/pg_probackup":
		return 3
	case "target/cnpg":
		return 4
	default:
		return 100
	}
}

func summaryDisplayName(summary FieldSummary) string {
	key := string(summary.Component) + "/" + summary.Implementation
	switch key {
	case "provider/wal-g":
		return "WAL-G provider"
	case "provider/barman":
		return "Barman provider"
	case "provider/pgbackrest":
		return "pgBackRest provider"
	case "provider/pg_probackup":
		return "pg_probackup provider"
	case "target/cnpg":
		return "CloudNativePG target"
	default:
		return summary.Implementation + " " + string(summary.Component)
	}
}

func markdownCodeList(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = "`" + markdownCellText(value) + "`"
	}
	return strings.Join(quoted, ", ")
}

func markdownCellText(value string) string {
	return strings.NewReplacer(
		"&", "&amp;",
		"|", "&#124;",
		"`", "&#96;",
		"\r", " ",
		"\n", " ",
	).Replace(value)
}

type versionToken struct {
	numeric bool
	value   string
}

func compareNaturalVersion(left, right string) int {
	leftTokens, rightTokens := versionTokens(left), versionTokens(right)
	limit := min(len(leftTokens), len(rightTokens))
	for index := 0; index < limit; index++ {
		leftToken, rightToken := leftTokens[index], rightTokens[index]
		if leftToken.numeric && rightToken.numeric {
			leftNumber := strings.TrimLeft(leftToken.value, "0")
			rightNumber := strings.TrimLeft(rightToken.value, "0")
			if leftNumber == "" {
				leftNumber = "0"
			}
			if rightNumber == "" {
				rightNumber = "0"
			}
			if len(leftNumber) != len(rightNumber) {
				return compareInt(len(leftNumber), len(rightNumber))
			}
			if leftNumber != rightNumber {
				return strings.Compare(leftNumber, rightNumber)
			}
			continue
		}
		if leftToken.numeric != rightToken.numeric {
			if leftToken.numeric {
				return -1
			}
			return 1
		}
		if leftToken.value != rightToken.value {
			return strings.Compare(leftToken.value, rightToken.value)
		}
	}
	if compared := compareInt(len(leftTokens), len(rightTokens)); compared != 0 {
		return compared
	}
	return strings.Compare(left, right)
}

func versionTokens(value string) []versionToken {
	value = strings.TrimPrefix(strings.TrimSpace(value), "v")
	if value == "" {
		return nil
	}
	tokens := make([]versionToken, 0, 8)
	start := 0
	numeric := isASCIIDigit(value[0])
	for index := 1; index < len(value); index++ {
		current := isASCIIDigit(value[index])
		if current == numeric {
			continue
		}
		tokens = append(tokens, versionToken{numeric: numeric, value: value[start:index]})
		start = index
		numeric = current
	}
	tokens = append(tokens, versionToken{numeric: numeric, value: value[start:]})
	return tokens
}

func compareInt(left, right int) int {
	switch {
	case left < right:
		return -1
	case left > right:
		return 1
	default:
		return 0
	}
}

func isASCIIDigit(value byte) bool {
	return value >= '0' && value <= '9'
}
