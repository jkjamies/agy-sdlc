package planner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"

	_ "embed"
)

var (
	//go:embed prompts/verification_plan_section.md
	verificationPlanSectionTemplate string
	//go:embed prompts/prior_verification_section.md
	priorVerificationSectionTemplate string
	//go:embed prompts/triage_repro_section.md
	triageReproSectionTemplate string
	//go:embed prompts/bug_repro_section.md
	bugReproSectionTemplate string
)

const triageReproJSONSchema = `{
  "type": "object",
  "required": ["workable", "kind", "risk", "reason", "needs_ui_repro"],
  "properties": {
    "workable": { "type": "boolean" },
    "kind": { "type": "string", "enum": ["bugfix", "feature", "docs", "test", "deps", "refactor", "other"] },
    "risk": { "type": "string", "enum": ["low", "medium", "high"] },
    "reason": { "type": "string" },
    "notes": { "type": "string" },
    "relevant_files": {
      "type": "array",
      "items": { "type": "string" }
    },
    "needs_ui_repro": { "type": "boolean" },
    "repro_hypothesis": {
      "type": "object",
      "properties": {
        "suspected_path": { "type": "string" },
        "steps": { "type": "array", "items": { "type": "string" } },
        "expected": { "type": "string" },
        "observed": { "type": "string" },
        "notes": { "type": "string" }
      }
    }
  }
}
`

func triageSchemaForConfig(cfg repoconfig.Config) string {
	if cfg.UIVerify.ReproEnabled() {
		return triageReproJSONSchema
	}
	return triageJSONSchema
}

func reproTriageInstructionSection(cfg repoconfig.Config) string {
	if !cfg.UIVerify.ReproEnabled() {
		return ""
	}
	return fmt.Sprintf(strings.TrimSpace(triageReproSectionTemplate), cfg.UIVerify.Provider, cfg.UIVerify.Platform)
}

const verificationPlanSchemaProperty = `"verification_plan": {
      "type": ["object", "null"],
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

const maxVerificationSkipReasonRunes = 300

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
          "symbols": {
            "type": "array",
            "items": { "type": "string" }
          },
          "why": { "type": "string" },
          "new_file": { "type": "boolean" }
        }
      }
    },
    ` + verificationPlanSchemaProperty + `,
    "verification_skip_reason": { "type": "string" }
  }
}
`

func planSchemaForConfig(cfg repoconfig.Config) string {
	if cfg.UIVerify.Enabled() {
		return planVerifyJSONSchema
	}
	return planJSONSchema
}

func verificationInstructionSection(cfg repoconfig.Config) string {
	if !cfg.UIVerify.Enabled() {
		return ""
	}
	return fmt.Sprintf(strings.TrimSpace(verificationPlanSectionTemplate), cfg.UIVerify.Provider, cfg.UIVerify.Platform)
}

func parseVerificationPlan(answer string, uiVerifyEnabled bool) (*uiverify.Plan, string, error) {
	var out struct {
		VerificationPlan       *uiverify.Plan `json:"verification_plan"`
		VerificationSkipReason string         `json:"verification_skip_reason"`
	}
	if err := json.Unmarshal([]byte(answer), &out); err != nil {
		return nil, "", fmt.Errorf("parse verification_plan: %w", err)
	}
	if out.VerificationPlan == nil {
		if !uiVerifyEnabled {
			return nil, "", nil
		}
		reason := strings.TrimSpace(out.VerificationSkipReason)
		if reason == "" {
			return nil, "", errors.New("verification_plan is required when ui_verify is enabled (or set verification_plan to null with a non-empty verification_skip_reason for non-UI changes)")
		}
		if len(secretscan.Found(reason)) > 0 {
			reason = "(withheld: matched credential pattern)"
		} else {
			reason = clipRunes(reason, maxVerificationSkipReasonRunes)
		}
		return nil, reason, nil
	}
	out.VerificationPlan.Normalize()
	if err := out.VerificationPlan.Validate(); err != nil {
		return nil, "", fmt.Errorf("verification_plan: %w", err)
	}
	return out.VerificationPlan, "", nil
}

func clipRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

func isHexSHA(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func formatBugReproForPlan(in Input) string {
	summary := strings.TrimSpace(in.ReproSummary)
	observed := strings.TrimSpace(in.ReproObserved)
	flow := strings.TrimSpace(in.ReproFlow)
	var safeShots []string
	for _, p := range in.stagedReproShots {
		if len(secretscan.Found(p)) == 0 {
			safeShots = append(safeShots, p)
		}
	}
	if summary == "" && observed == "" && flow == "" && len(safeShots) == 0 {
		return ""
	}
	var b strings.Builder
	if sha := strings.TrimSpace(in.ReproBaseSHA); isHexSHA(sha) {
		fmt.Fprintf(&b, "Reproduced on base commit: %s\n", sha)
	}
	if summary != "" {
		if len(secretscan.Found(summary)) > 0 {
			summary = "(withheld: matched credential pattern)"
		}
		fmt.Fprintf(&b, "Summary: %s\n", clip(summary, uiverify.MaxReproSummaryBytes))
	}
	if observed != "" {
		if len(secretscan.Found(observed)) > 0 {
			observed = "(withheld: matched credential pattern)"
		}
		fmt.Fprintf(&b, "Observed behavior: %s\n", clip(observed, uiverify.MaxReproObservedBytes))
	}
	if flow != "" {
		if len(secretscan.Found(flow)) > 0 {
			flow = "(withheld: matched credential pattern)"
		}
		fmt.Fprintf(&b, "\nConfirmed failing Maestro repro flow (repro.yaml — fails on unpatched base_branch, should pass once fixed):\n```yaml\n%s\n```\n", clip(flow, uiverify.MaxReproFlowBytes))
	}
	if len(safeShots) > 0 {
		b.WriteString("\nRead-only reproduction screenshots (inspect with read_file):\n")
		for _, p := range safeShots {
			fmt.Fprintf(&b, "- %s\n", p)
		}
	}
	return strings.TrimSpace(b.String())
}

func openConfinedReproRoot(reproDir string) (*os.Root, error) {
	clean := filepath.Clean(reproDir)
	if clean == "" || clean == "." || clean == string(filepath.Separator) {
		return nil, errors.New("empty repro dir")
	}
	base := filepath.Base(clean)
	parent := filepath.Dir(clean)
	rootDir := parent
	segs := []string{base}
	if base == "repro" && filepath.Base(parent) == "out" {
		rootDir = filepath.Dir(parent)
		segs = []string{"out", "repro"}
	}
	cur, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, err
	}
	for _, seg := range segs {
		info, lerr := cur.Lstat(seg)
		if lerr != nil || !info.IsDir() {
			_ = cur.Close()
			return nil, errors.New("repro dir is not a real directory")
		}
		next, oerr := cur.OpenRoot(seg)
		_ = cur.Close()
		if oerr != nil {
			return nil, oerr
		}
		cur = next
	}
	return cur, nil
}

func stagePlanReproScreenshots(reproDir string, relPaths []string) (string, []string) {
	if reproDir == "" || len(relPaths) == 0 {
		return "", nil
	}
	root, err := openConfinedReproRoot(reproDir)
	if err != nil {
		return "", nil
	}
	defer root.Close()
	stageDir, err := os.MkdirTemp("", "agy-plan-repro-*")
	if err != nil {
		return "", nil
	}
	if err := os.Chmod(stageDir, 0o700); err != nil {
		_ = os.RemoveAll(stageDir)
		return "", nil
	}
	var staged []string
	seen := make(map[string]bool)
	for _, rel := range relPaths {
		if len(staged) >= uiverify.MaxReproScreenshots {
			break
		}
		rel = strings.TrimSpace(rel)
		if !uiverify.ValidArtifactRelPath(rel) || seen[rel] {
			continue
		}
		ext := strings.ToLower(filepath.Ext(rel))
		if ext != ".png" && ext != ".jpg" && ext != ".jpeg" {
			continue
		}
		info, err := root.Lstat(rel)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > uiverify.DefaultMaxScreenshotSize {
			continue
		}
		f, err := root.Open(rel)
		if err != nil {
			continue
		}
		got, serr := f.Stat()
		if serr != nil || !os.SameFile(info, got) {
			_ = f.Close()
			continue
		}
		data, rerr := io.ReadAll(io.LimitReader(f, uiverify.DefaultMaxScreenshotSize+1))
		_ = f.Close()
		if rerr != nil || int64(len(data)) > uiverify.DefaultMaxScreenshotSize || !hasImageMagic(data, ext) {
			continue
		}
		name := fmt.Sprintf("repro-%02d-%s", len(staged)+1, filepath.Base(rel))
		if len(secretscan.Found(rel)) > 0 || len(secretscan.Found(name)) > 0 {
			name = fmt.Sprintf("repro-%02d%s", len(staged)+1, ext)
		}
		dst := filepath.Join(stageDir, name)
		if err := os.WriteFile(dst, data, 0o400); err != nil {
			continue
		}
		seen[rel] = true
		staged = append(staged, dst)
	}
	if len(staged) == 0 {
		_ = os.RemoveAll(stageDir)
		return "", nil
	}
	return stageDir, staged
}

func hasImageMagic(data []byte, ext string) bool {
	pngSig := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	switch ext {
	case ".png":
		return len(data) >= len(pngSig) && bytes.Equal(data[:len(pngSig)], pngSig)
	case ".jpg", ".jpeg":
		return len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff
	default:
		return false
	}
}
