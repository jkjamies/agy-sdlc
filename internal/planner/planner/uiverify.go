package planner

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"

	_ "embed"
)

var (
	//go:embed prompts/verification_plan_section.md
	verificationPlanSectionTemplate string
	//go:embed prompts/prior_verification_section.md
	priorVerificationSectionTemplate string
)

const verificationPlanSchemaProperty = `"verification_plan": {
      "type": "object",
      "required": ["summary", "scenarios"],
      "properties": {
        "summary": { "type": "string" },
        "notes": { "type": "array", "items": { "type": "string" } },
        "scenarios": {
          "type": "array",
          "items": {
            "type": "object",
            "required": ["id", "title", "kind", "steps", "expected"],
            "properties": {
              "id": { "type": "string" },
              "title": { "type": "string" },
              "kind": { "type": "string", "enum": ["happy_path", "bug_repro", "edge_case", "regression"] },
              "preconditions": { "type": "array", "items": { "type": "string" } },
              "steps": { "type": "array", "items": { "type": "string" } },
              "expected": { "type": "array", "items": { "type": "string" } }
            }
          }
        }
      }
    }`

const planVerifyJSONSchema = `{
  "type": "object",
  "required": ["plan", "questions", "verification_plan"],
  "properties": {
    "plan": { "type": "string" },
    "questions": {
      "type": "array",
      "items": { "type": "string" }
    },
    "targets": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["path"],
        "properties": {
          "path": { "type": "string" },
          "symbols": { "type": "array", "items": { "type": "string" } },
          "why": { "type": "string" },
          "new_file": { "type": "boolean" }
        }
      }
    },
    ` + verificationPlanSchemaProperty + `
  }
}
`

const triagePlanVerifyJSONSchema = `{
  "type": "object",
  "required": ["workable", "kind", "risk", "reason", "plan", "questions"],
  "properties": {
    "workable": { "type": "boolean" },
    "kind": { "type": "string", "enum": ["bugfix", "feature", "docs", "test", "deps", "refactor", "other"] },
    "risk": { "type": "string", "enum": ["low", "medium", "high"] },
    "reason": { "type": "string" },
    "plan": { "type": "string" },
    "questions": {
      "type": "array",
      "items": { "type": "string" }
    },
    "targets": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["path"],
        "properties": {
          "path": { "type": "string" },
          "symbols": { "type": "array", "items": { "type": "string" } },
          "why": { "type": "string" },
          "new_file": { "type": "boolean" }
        }
      }
    },
    ` + verificationPlanSchemaProperty + `
  }
}
`

func planSchemaForConfig(cfg repoconfig.Config) string {
	if cfg.UIVerify.Enabled() {
		return planVerifyJSONSchema
	}
	return planJSONSchema
}

func triagePlanSchemaForConfig(cfg repoconfig.Config) string {
	if cfg.UIVerify.Enabled() {
		return triagePlanVerifyJSONSchema
	}
	return triagePlanJSONSchema
}

func verificationInstructionSection(cfg repoconfig.Config) string {
	if !cfg.UIVerify.Enabled() {
		return ""
	}
	return fmt.Sprintf(strings.TrimSpace(verificationPlanSectionTemplate), cfg.UIVerify.Provider, cfg.UIVerify.Platform)
}

func parseVerificationPlan(answer string, required bool) (*uiverify.Plan, error) {
	var out struct {
		VerificationPlan *uiverify.Plan `json:"verification_plan"`
	}
	if err := json.Unmarshal([]byte(answer), &out); err != nil {
		return nil, fmt.Errorf("parse verification_plan: %w", err)
	}
	if out.VerificationPlan == nil {
		if required {
			return nil, errors.New("verification_plan is required when ui_verify is enabled")
		}
		return nil, nil
	}
	out.VerificationPlan.Normalize()
	if err := out.VerificationPlan.Validate(); err != nil {
		return nil, fmt.Errorf("verification_plan: %w", err)
	}
	return out.VerificationPlan, nil
}
