package toolversion

import (
	"strings"
	"unicode/utf8"

	"github.com/r314tive/pgdrill/internal/jsonutil"
	"github.com/r314tive/pgdrill/internal/model"
)

const maxVersionLineBytes = 512

func Text(tool model.ToolType, stdout, stderr string) string {
	if tool == model.ToolKubectl {
		var output struct {
			ClientVersion struct {
				GitVersion string `json:"gitVersion"`
			} `json:"clientVersion"`
		}
		if jsonutil.DecodeOne([]byte(stdout), &output) == nil && output.ClientVersion.GitVersion != "" {
			return output.ClientVersion.GitVersion
		}
	}
	return FirstOutputLine(stdout, stderr)
}

func FirstOutputLine(values ...string) string {
	for _, value := range values {
		for _, line := range strings.Split(value, "\n") {
			line = strings.Join(strings.Fields(line), " ")
			if line == "" {
				continue
			}
			if len(line) > maxVersionLineBytes {
				limit := maxVersionLineBytes
				for limit > 0 && !utf8.ValidString(line[:limit]) {
					limit--
				}
				return line[:limit] + "..."
			}
			return line
		}
	}
	return ""
}
