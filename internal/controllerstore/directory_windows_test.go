//go:build windows

package controllerstore

import "testing"

func TestPathWithinWindowsVolumesAndCase(t *testing.T) {
	tests := []struct {
		name      string
		root      string
		candidate string
		want      bool
	}{
		{name: "same path ignoring case", root: `C:\Pgdrill\State`, candidate: `c:\pgdrill\state`, want: true},
		{name: "child ignoring case", root: `C:\Pgdrill\State`, candidate: `c:\PGDRILL\STATE\child`, want: true},
		{name: "sibling", root: `C:\Pgdrill\State`, candidate: `C:\Pgdrill\State-Backup`, want: false},
		{name: "other volume", root: `C:\Pgdrill\State`, candidate: `D:\Pgdrill\Backup`, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := pathWithin(test.root, test.candidate)
			if err != nil {
				t.Fatalf("pathWithin() error = %v", err)
			}
			if got != test.want {
				t.Fatalf("pathWithin() = %t, want %t", got, test.want)
			}
		})
	}
}
