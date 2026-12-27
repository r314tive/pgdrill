package toolversion

import (
	"strings"
	"testing"
)

func TestConstraintCheck(t *testing.T) {
	tests := []struct {
		name       string
		constraint Constraint
		output     string
		want       string
		wantError  string
	}{
		{
			name:       "modern minimum",
			constraint: Constraint{Minimum: "3.12.0", MaximumExclusive: "4.0.0"},
			output:     "3.12.0 Barman by EnterpriseDB",
			want:       "3.12.0",
		},
		{
			name:       "modern current",
			constraint: Constraint{Minimum: "3.12.0", MaximumExclusive: "4.0.0"},
			output:     "3.19.1 Barman by EnterpriseDB",
			want:       "3.19.1",
		},
		{
			name:       "modern too old",
			constraint: Constraint{Minimum: "3.12.0", MaximumExclusive: "4.0.0"},
			output:     "3.11.1 Barman by EnterpriseDB",
			want:       "3.11.1",
			wantError:  "does not satisfy >=3.12.0",
		},
		{
			name:       "modern future major",
			constraint: Constraint{Minimum: "3.12.0", MaximumExclusive: "4.0.0"},
			output:     "4.0.0 Barman by EnterpriseDB",
			want:       "4.0.0",
			wantError:  "does not satisfy >=3.12.0,<4.0.0",
		},
		{
			name: "explicit WAL-G version token",
			constraint: Constraint{
				Minimum:          "3.0.7",
				MaximumExclusive: "4.0.0",
				TokenIndex:       2,
			},
			output: "wal-g version v3.0.8 abcdef PostgreSQL",
			want:   "3.0.8",
		},
		{
			name:       "legacy two-component version",
			constraint: Constraint{Minimum: "2.4.0", MaximumExclusive: "2.5.0"},
			output:     "2.4 Barman by 2ndQuadrant",
			want:       "2.4.0",
		},
		{
			name:       "legacy patch version",
			constraint: Constraint{Minimum: "2.4.0", MaximumExclusive: "2.5.0"},
			output:     "v2.4.7 Barman",
			want:       "2.4.7",
		},
		{
			name:       "legacy upper bound",
			constraint: Constraint{Minimum: "2.4.0", MaximumExclusive: "2.5.0"},
			output:     "2.5 Barman",
			want:       "2.5.0",
			wantError:  "does not satisfy >=2.4.0,<2.5.0",
		},
		{
			name:       "empty output",
			constraint: Constraint{Minimum: "2.4.0"},
			wantError:  "version output is empty",
		},
		{
			name:       "non-numeric",
			constraint: Constraint{Minimum: "2.4.0"},
			output:     "Barman 2.4",
			wantError:  "major.minor",
		},
		{
			name:       "missing explicit version token",
			constraint: Constraint{Minimum: "3.0.7", TokenIndex: 2},
			output:     "wal-g version",
			wantError:  "no token at index 2",
		},
		{
			name:       "negative version token",
			constraint: Constraint{Minimum: "3.0.7", TokenIndex: -1},
			output:     "3.0.7",
			wantError:  "must not be negative",
		},
		{
			name:       "no bounds",
			constraint: Constraint{},
			output:     "2.4",
			want:       "2.4.0",
			wantError:  "has no bounds",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := test.constraint.Check(test.output)
			if got != test.want {
				t.Errorf("check() version = %q, want %q", got, test.want)
			}
			if test.wantError == "" && err != nil {
				t.Fatalf("check() error = %v", err)
			}
			if test.wantError != "" && (err == nil || !strings.Contains(err.Error(), test.wantError)) {
				t.Fatalf("check() error = %v, want %q", err, test.wantError)
			}
		})
	}
}

func TestConstraintRejectsInvalidBounds(t *testing.T) {
	for _, constraint := range []Constraint{
		{Minimum: "3.12"},
		{Minimum: "three.12.0"},
		{MaximumExclusive: "3.20"},
		{MaximumExclusive: "3.20.0-rc1"},
	} {
		if _, err := constraint.Check("3.19.1"); err == nil {
			t.Fatalf("check() accepted invalid constraint %#v", constraint)
		}
	}
}

func TestWALGSelectedBackupV6(t *testing.T) {
	for _, tc := range []struct {
		output   string
		accepted bool
	}{
		{"wal-g version v3.0.7", false},
		{"wal-g version v3.0.8 fixture PostgreSQL", true},
		{"wal-g version v3.1.0", true},
		{"wal-g version v4.0.0", false},
		{"other version v3.0.8", false},
		{"wal-g version v3.0.8-rc1", false},
	} {
		_, err := WALGSelectedBackupV6().Check(tc.output)
		if (err == nil) != tc.accepted {
			t.Errorf("Check(%q): %v, accepted=%v", tc.output, err, tc.accepted)
		}
	}
}
