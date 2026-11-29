package core

import (
	"testing"

	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/workflow"
)

func TestPlanningCatalogKeepsLegacyOperationsTheEditPins(t *testing.T) {
	reg := ops.Builtin()
	reg.Register(ops.Op{OpSpec: workflow.OpSpec{Name: "cli.gh.api_get", Version: "1", Effect: workflow.EffectRead}})
	has := func(specs []workflow.OpSpec) bool {
		for _, spec := range specs {
			if spec.Ref() == "cli.gh.api_get@1" {
				return true
			}
		}
		return false
	}
	if has(planningOperations(reg, pinnedOperations(nil))) {
		t.Fatal("a new plan sees the legacy GitHub read")
	}
	current := &workflow.Definition{Steps: []workflow.Step{{ID: "read", Op: "cli.gh.api_get@1"}}}
	if !has(planningOperations(reg, pinnedOperations(current))) {
		t.Fatal("an edit lost the operation its workflow pins")
	}
}
