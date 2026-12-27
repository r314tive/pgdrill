package toolversion

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestText(t *testing.T) {
	tests := []struct {
		name   string
		tool   model.ToolType
		stdout string
		stderr string
		want   string
	}{
		{
			name:   "stdout",
			tool:   model.ToolWALG,
			stdout: "\n WAL-G   v3.0.8 \nignored",
			want:   "WAL-G v3.0.8",
		},
		{
			name:   "stderr fallback",
			tool:   model.ToolBarman,
			stderr: "barman 3.14.1\n",
			want:   "barman 3.14.1",
		},
		{
			name:   "kubectl JSON",
			tool:   model.ToolKubectl,
			stdout: `{"clientVersion":{"gitVersion":"v1.34.1"}}`,
			want:   "v1.34.1",
		},
		{
			name:   "invalid kubectl JSON fallback",
			tool:   model.ToolKubectl,
			stdout: "kubectl v1.34.1",
			want:   "kubectl v1.34.1",
		},
		{name: "empty", tool: model.ToolWALG},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := Text(test.tool, test.stdout, test.stderr); got != test.want {
				t.Fatalf("Text() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestFirstOutputLineBoundsResult(t *testing.T) {
	value := strings.Repeat("x", maxVersionLineBytes+1)
	want := strings.Repeat("x", maxVersionLineBytes) + "..."
	if got := FirstOutputLine(value); got != want {
		t.Fatalf("FirstOutputLine() length = %d, want %d", len(got), len(want))
	}
}

func TestFirstOutputLinePreservesUTF8AtBoundary(t *testing.T) {
	value := strings.Repeat("x", maxVersionLineBytes-1) + "éx"
	got := FirstOutputLine(value)
	if !utf8.ValidString(got) {
		t.Fatalf("FirstOutputLine() returned invalid UTF-8: %q", got)
	}
	if got != strings.Repeat("x", maxVersionLineBytes-1)+"..." {
		t.Fatalf("FirstOutputLine() = %q", got)
	}
}
