package fleetplan

import (
	"reflect"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/planner"
)

func TestServiceCompileFileMatchesTypedCompilation(t *testing.T) {
	path := "../../planner/testdata/fleet.yaml"
	fleet, err := planner.LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	typedPlan, err := (Service{}).Compile(fleet)
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}
	filePlan, err := (Service{}).CompileFile(path)
	if err != nil {
		t.Fatalf("CompileFile() error = %v", err)
	}
	if !reflect.DeepEqual(filePlan, typedPlan) {
		t.Fatalf("CompileFile() plan differs from Compile() plan")
	}
}

func TestServicePreservesPlacementRejectionsAsPlanData(t *testing.T) {
	fleet, err := planner.LoadFile("../../planner/testdata/fleet.yaml")
	if err != nil {
		t.Fatal(err)
	}
	fleet.DrillSets[0].TargetSelector = planner.Selector{IDs: []string{"restore-a"}}

	plan, err := (Service{}).Compile(fleet)
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}
	if len(plan.Rejections) != 1 || plan.Rejections[0].Code != "no_compatible_target" {
		t.Fatalf("Compile() rejections = %#v", plan.Rejections)
	}
}

func TestServiceReturnsLoadAndValidationErrorsUnchanged(t *testing.T) {
	if _, err := (Service{}).CompileFile("missing.yaml"); err == nil || !strings.Contains(err.Error(), "open fleet file") {
		t.Fatalf("CompileFile() error = %v, want load error", err)
	}
	if _, err := (Service{}).Compile(planner.Fleet{}); err == nil || !strings.Contains(err.Error(), "schema_version") {
		t.Fatalf("Compile() error = %v, want validation error", err)
	}
}
