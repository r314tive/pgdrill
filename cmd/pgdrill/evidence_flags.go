package main

import (
	"flag"
	"fmt"
	"strings"
)

// A second value must never replace a trust input, even with an empty value.
// Omission is handled separately by the command's mode selection.
func evidenceFlag(fs *flag.FlagSet, name, usage string) *string {
	var value string
	fs.Func(name, usage, func(s string) error {
		if value != "" {
			return fmt.Errorf("duplicate -%s", name)
		}
		if strings.TrimSpace(s) == "" {
			return fmt.Errorf("empty -%s", name)
		}
		value = s
		return nil
	})
	return &value
}

func reportDigestFlag(fs *flag.FlagSet) *string {
	return evidenceFlag(fs, "report-digest", "independently retained SHA-256 of the terminal report")
}

// Both spellings select the same input, including during recovery.
func bindConfigPath(fs *flag.FlagSet, path *string, usage string) {
	set := func(value string) error {
		if *path != "" {
			return fmt.Errorf("specify only one configuration file with -f or -config")
		}
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("empty configuration path")
		}
		*path = value
		return nil
	}
	fs.Func("f", usage, set)
	fs.Func("config", usage, set)
}
