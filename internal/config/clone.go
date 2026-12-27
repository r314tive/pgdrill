package config

import (
	"maps"
	"slices"
)

// Clone detaches execution inputs from the caller before normalization,
// intent validation and preparation of long-lived adapters.
func (c Config) Clone() Config {
	p := &c.Provider
	p.Env = maps.Clone(p.Env)
	p.RedactValues = slices.Clone(p.RedactValues)
	p.WALVerify.Checks = slices.Clone(p.WALVerify.Checks)
	p.WALVerify.RedactValues = slices.Clone(p.WALVerify.RedactValues)
	p.BarmanVerify.RedactValues = slices.Clone(p.BarmanVerify.RedactValues)
	p.BarmanManifest.RedactValues = slices.Clone(p.BarmanManifest.RedactValues)
	p.PGBackRest.RedactValues = slices.Clone(p.PGBackRest.RedactValues)
	p.PGBackRestVerify.RedactValues = slices.Clone(p.PGBackRestVerify.RedactValues)
	p.PGProbackupValidate.RedactValues = slices.Clone(p.PGProbackupValidate.RedactValues)
	c.Target.Env = maps.Clone(c.Target.Env)
	c.Target.Labels = maps.Clone(c.Target.Labels)
	c.Target.RedactValues = slices.Clone(c.Target.RedactValues)
	if c.Recovery.Inclusive != nil {
		v := *c.Recovery.Inclusive
		c.Recovery.Inclusive = &v
	}
	c.Restore.VerifyBackup.Ignore = slices.Clone(c.Restore.VerifyBackup.Ignore)
	c.Restore.VerifyBackup.RedactValues = slices.Clone(c.Restore.VerifyBackup.RedactValues)
	c.Probes = slices.Clone(c.Probes)
	for i := range c.Probes {
		probe := &c.Probes[i]
		probe.Args = maps.Clone(probe.Args)
		probe.RedactValues = slices.Clone(probe.RedactValues)
	}
	return c
}
