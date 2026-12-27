//go:build linux

package local

import (
	"errors"
	"fmt"
	"os"
	"testing"
)

func TestNormalizeLinuxProcessStatReadError(t *testing.T) {
	otherErr := errors.New("read failed")
	tests := []struct {
		name string
		err  error
		want error
	}{
		{name: "nil", err: nil, want: nil},
		{name: "not exist", err: os.ErrNotExist, want: os.ErrProcessDone},
		{name: "wrapped not exist", err: fmt.Errorf("read process stat: %w", os.ErrNotExist), want: os.ErrProcessDone},
		{name: "other", err: otherErr, want: otherErr},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := normalizeLinuxProcessStatReadError(test.err)
			if !errors.Is(got, test.want) || (test.want == nil && got != nil) {
				t.Fatalf("normalizeLinuxProcessStatReadError(%v) = %v, want %v", test.err, got, test.want)
			}
		})
	}
}
