// SPDX-License-Identifier: Apache-2.0

package webauto

import (
	"strings"
	"testing"
)

// G14 (root out/cli-core-g14-design.md): the planner seat resolves field by
// field like the other seats (recipe > automation.<kind> > automation.loop);
// it has no built-in model, and a plan: block without one is an error.

func TestResolvePlanOffWithoutABlock(t *testing.T) {
	if p, on, err := ResolvePlan(nil, &LoopConfig{Do: &StepConfig{Model: "m"}}, nil); on || err != nil || p != (PlanConfig{}) {
		t.Fatalf("no plan block anywhere must leave routing off: %+v %v %v", p, on, err)
	}
}

func TestResolvePlanPrecedenceAndDefaults(t *testing.T) {
	recipe := &LoopConfig{Plan: &PlanConfig{MaxSteps: 5}}
	kind := &LoopConfig{Plan: &PlanConfig{Model: "kind-model", Effort: "high"}}
	global := &LoopConfig{Plan: &PlanConfig{Model: "global-model", MaxReplans: 4}}
	p, on, err := ResolvePlan(recipe, kind, global)
	if err != nil || !on {
		t.Fatal(on, err)
	}
	if p.Model != "kind-model" || p.Effort != "high" || p.MaxSteps != 5 || p.MaxReplans != 4 || p.StepAttempts != 2 {
		t.Fatalf("%+v", p)
	}
	p, _, _ = ResolvePlan(&LoopConfig{Plan: &PlanConfig{Model: "recipe-model"}}, kind, global)
	if p.Model != "recipe-model" || p.MaxSteps != 8 || p.MaxReplans != 4 {
		t.Fatalf("recipe model + defaults: %+v", p)
	}
}

func TestResolvePlanNeedsAModel(t *testing.T) {
	_, _, err := ResolvePlan(&LoopConfig{Plan: &PlanConfig{MaxSteps: 3}}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "plan.model") {
		t.Fatalf("a plan block without a model anywhere must name the key: %v", err)
	}
	if _, _, err := ResolvePlan(&LoopConfig{Plan: &PlanConfig{Model: "m", MaxSteps: 99}}, nil, nil); err == nil {
		t.Fatal("max_steps over 20 must be refused")
	}
}
