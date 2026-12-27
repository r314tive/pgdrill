package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
	"github.com/r314tive/pgdrill/internal/preflight"
)

func TestDoctorTextExplainsScopeAndNextStep(t *testing.T) {
	for _, target := range []model.RestoreTargetType{model.RestoreTargetLocal, model.RestoreTargetKubernetes} {
		for _, status := range []model.DrillStatus{model.DrillStatusPassed, model.DrillStatusFailed, model.DrillStatusAborted} {
			t.Run(string(target)+"/"+string(status), func(t *testing.T) {
				result := preflight.Result{Target: target, Status: status}
				if status != model.DrillStatusAborted {
					checkStatus := model.CheckStatusPassed
					if status == model.DrillStatusFailed {
						checkStatus = model.CheckStatusFailed
					}
					result.Checks = []model.Check{{Name: "tool.psql", Status: checkStatus, Attributes: map[string]string{"tool": "psql"}}}
				}
				var output bytes.Buffer
				if err := writeDoctorText(&output, result); err != nil {
					t.Fatal(err)
				}
				wantScope := "Kubernetes access and recovery resources are not checked"
				if target == model.RestoreTargetLocal {
					wantScope = "backup availability and recovery are not checked"
				}
				if !strings.Contains(output.String(), wantScope) {
					t.Fatalf("missing scope: %s", &output)
				}
				wantNext := "review the incomplete checks and rerun doctor"
				if status == model.DrillStatusFailed {
					wantNext = "review failed executable paths, permissions and versions"
				} else if status == model.DrillStatusPassed {
					wantNext = "review the recovery manifest and cluster-side permissions"
					if target == model.RestoreTargetLocal {
						wantNext = "inspect the approved repository with pgdrill catalog list -f <config>"
					}
				}
				if !strings.Contains(output.String(), wantNext) {
					t.Fatalf("missing next step: %s", &output)
				}
				if (status != model.DrillStatusPassed || target != model.RestoreTargetLocal) && strings.Contains(output.String(), "catalog list") {
					t.Fatalf("suggested catalog access for failed/incomplete or Kubernetes preflight: %s", &output)
				}
				if strings.Contains(output.String(), "pgdrill run") {
					t.Fatalf("preflight suggests a restore before repository review: %s", &output)
				}
				if err := writeDoctorText(failingOutputWriter{}, result); err == nil {
					t.Fatal("output failure was ignored")
				}
			})
		}
	}
}
