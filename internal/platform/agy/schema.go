package agy

// ReportSchema is passed to --json-schema. It is the shape of Report, and the
// two must change together.
const ReportSchema = `{
  "type": "object",
  "required": ["outcome", "summary", "files_changed", "checks_run"],
  "properties": {
    "outcome": { "type": "string", "enum": ["done", "blocked"] },
    "summary": { "type": "string" },
    "files_changed": { "type": "array", "items": { "type": "string" } },
    "checks_run": { "type": "array", "items": { "type": "string" } },
    "open_questions": { "type": "array", "items": { "type": "string" } },
    "findings": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["id", "verdict", "note"],
        "properties": {
          "id": { "type": "string" },
          "verdict": { "type": "string", "enum": ["fixed", "invalid", "needs_person"] },
          "note": { "type": "string" }
        }
      }
    },
    "reachability_notes": { "type": "array", "items": { "type": "string" } }
  }
}
`

// ResolveSchema is ReportSchema plus an answer to every review thread, for
// runs that fix a pull request's threads.
const ResolveSchema = `{
  "type": "object",
  "required": ["outcome", "summary", "files_changed", "checks_run", "threads"],
  "properties": {
    "outcome": { "type": "string", "enum": ["done", "blocked"] },
    "summary": { "type": "string" },
    "files_changed": { "type": "array", "items": { "type": "string" } },
    "checks_run": { "type": "array", "items": { "type": "string" } },
    "open_questions": { "type": "array", "items": { "type": "string" } },
    "findings": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["id", "verdict", "note"],
        "properties": {
          "id": { "type": "string" },
          "verdict": { "type": "string", "enum": ["fixed", "invalid", "needs_person"] },
          "note": { "type": "string" }
        }
      }
    },
    "threads": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["id", "verdict", "note"],
        "properties": {
          "id": { "type": "string" },
          "verdict": { "type": "string", "enum": ["fixed", "invalid", "needs_person"] },
          "note": { "type": "string" }
        }
      }
    },
    "reachability_notes": { "type": "array", "items": { "type": "string" } }
  }
}
`

// ReviewSchema is passed to --json-schema for read-only adversarial agy code
// review turns and post-fix delta audits.
const ReviewSchema = `{
  "type": "object",
  "required": ["summary", "findings"],
  "properties": {
    "summary": { "type": "string" },
    "findings": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["file", "severity", "diff_origin", "confidence", "title", "evidence", "comment"],
        "properties": {
          "file": { "type": "string" },
          "start_line": { "type": "integer" },
          "end_line": { "type": "integer" },
          "severity": { "type": "string", "enum": ["critical", "major", "minor", "nitpick"] },
          "diff_origin": { "type": "string", "enum": ["introduced", "pre_existing"] },
          "confidence": { "type": "string", "enum": ["high", "medium", "low"] },
          "title": { "type": "string" },
          "evidence": { "type": "string" },
          "comment": { "type": "string" },
          "suggested_fix": { "type": "string" }
        }
      }
    },
    "spec_gaps": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["requirement", "severity", "comment"],
        "properties": {
          "requirement": { "type": "string" },
          "severity": { "type": "string", "enum": ["critical", "major", "minor"] },
          "comment": { "type": "string" },
          "suggested_fix": { "type": "string" }
        }
      }
    },
    "test_gaps": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["title", "severity", "comment"],
        "properties": {
          "file": { "type": "string" },
          "severity": { "type": "string", "enum": ["major", "minor"] },
          "title": { "type": "string" },
          "comment": { "type": "string" },
          "suggested_fix": { "type": "string" }
        }
      }
    }
  }
}
`
