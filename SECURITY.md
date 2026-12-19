# Security Policy

## Supported Versions

Security fixes are applied to the `main` branch and the latest tagged release.

| Version | Supported |
| --- | --- |
| `main` / latest release | Yes |
| Older releases | No |

## Reporting a Vulnerability

Please report security vulnerabilities privately through **GitHub Private Vulnerability Reporting**:

- Open a private report at <https://github.com/jkjamies/agy-sdlc/security/advisories/new> (or via the repository's **Security → Advisories → Report a vulnerability** tab).
- **Do not** open a public GitHub issue, discussion, or pull request for an undisclosed vulnerability.

### What to Include

To help reproduce and triage the issue quickly, please include:

- The affected component, binary, or subcommand (`agy-orchestrator`, `agy-worker`, local Web UI, publisher, hydrator, etc.).
- Clear reproduction steps or a minimal proof of concept.
- Expected vs. observed security impact.
- Any suggested fix or mitigation (optional).

Reports are reviewed on a best-effort basis; you can expect an initial acknowledgment within a few days and coordinated disclosure once a fix is ready.

## Threat Model and Scope

`agy-sdlc`'s threat model and defense-in-depth rules are documented in [okf/standards/security.md](okf/standards/security.md).

### In Scope

Reports involving bypasses of the framework's documented trust boundaries are in scope, including:

- Prompt-injection escapes across untrusted input fencing, defusing, or `secretscan` credential checks.
- Command injection, shell execution, or argument smuggling when invoking external tools (`git`, `agy`, `coderabbit`, check commands, or UI verification drivers).
- Bypasses of hard `protected_paths`, review-held path holding, symlink/submodule checks, or lease-checked `agy/` branch push guards.
- Credential or token leakage in logs, patches, PR/ticket comments, hydrated context bundles, or error messages.
- Authentication, authorization, CSRF, `Origin`/`Sec-Fetch-Site`/`Host`, or CSP bypasses in the loopback Web UI (`internal/orchestrator/page`).
- Git bare-mirror or checkout isolation escapes (`internal/platform/gitx`) and worker-slot or two-user Unix socket isolation escapes.
- Webhook HMAC-SHA256 verification or replay-protection bypasses (`internal/orchestrator/intake`).

### Out of Scope / Documented Trade-offs

- **Single-user `--shared-user` mode:** Running `agy-orchestrator serve --shared-user` or `agy-worker run --shared-user` intentionally executes target repository checks as the same OS user that holds local credentials; strong OS user isolation requires the two-user `--worker-socket` setup described in [okf/tooling/machine-setup.md](okf/tooling/machine-setup.md).
- **Optional `sandbox_checks` Seatbelt profile:** Documented as a defense-in-depth bar rather than a complete OS security boundary on a shared user account.
- **Vulnerabilities in third-party tools** (`agy`, CodeRabbit, Maestro, Playwright, GitHub, Jira) unless triggered or amplified by unsafe handling inside `agy-sdlc`.
