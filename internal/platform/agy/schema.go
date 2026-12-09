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
    }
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
    }
  }
}
`
