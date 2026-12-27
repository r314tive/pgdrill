package testkit

// MaxSemanticFuzzInputBytes keeps parser and validator fuzzing focused on
// structure and invariants. Production input-size boundaries are tested
// separately with deterministic tests.
const MaxSemanticFuzzInputBytes = 256 << 10
