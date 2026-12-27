package command

import (
	"os"
	"slices"
)

// Environment keeps inherited credentials private and separate from the
// invocation overrides that go into plans and command evidence. Its zero
// value preserves the normal per-command inheritance policy.
type Environment struct {
	entries []string
}

func CaptureEnvironment() Environment {
	return Environment{entries: os.Environ()}
}

func (e Environment) Environ() []string {
	if e.entries == nil {
		return os.Environ()
	}
	return slices.Clone(e.entries)
}
