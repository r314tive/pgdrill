package fleetplan

import "github.com/r314tive/pgdrill/internal/planner"

// Service compiles secret-free fleet inventory into an immutable bounded plan.
// It does not admit, schedule, assign, or execute planned runs.
type Service struct{}

// Compile validates and compiles one typed fleet document.
func (Service) Compile(fleet planner.Fleet) (planner.Plan, error) {
	return planner.Build(fleet)
}

// CompileFile loads, validates, and compiles one fleet document.
func (s Service) CompileFile(path string) (planner.Plan, error) {
	fleet, err := planner.LoadFile(path)
	if err != nil {
		return planner.Plan{}, err
	}
	return s.Compile(fleet)
}
