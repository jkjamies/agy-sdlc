---
type: Tooling
title: Lint rules
description: The Go tests that hold the module's source to Google's Go Style Guide where a parser can, each naming the guide's section, beside the module's own rules, and what gofmt, vet and review hold instead.
tags: [lint, style, go, tests]
resource: internal/check/lintcheck
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-16T03:51:00Z }
verified: { by: human:jkjamies, at: 2026-11-18T15:52:00Z }
---

# Lint rules

`internal/check/lintcheck` reads every Go file of the repository (skipping
dot-directories, `testdata`, and `node_modules`—so `scripts/okf/*.go` is
checked too) with the Go parser, comments too, and its 36 tests are the rules.
`go test ./...` runs them, and so do [CI](/tooling/ci-gates.md)'s `go / static`
(`make arch`) and `go / cover` (`make cover`) jobs. A finding names the file, the
line and the guide's section, such as `(Style Decisions, Error strings)`,
or says the rule is the module's own.

The code follows [Google's Go Style Guide](https://google.github.io/styleguide/go/)
([Go conventions](/standards/go-conventions.md)). These rules are the part a
parser can hold. The rest is held by `gofmt -s` and `go vet`, or by review.
A rule's file is the guide's section: `naming`, `commentary`, `imports`,
`errors`, `language`, `libraries` and `testing`.

## Style Decisions

| Section | Test | Holds |
|---|---|---|
| Receiver names | `TestReceiversAreShortAndTheSameInEveryMethod` | one or two letters, the same in every method of a type, never `_` |
| Initialisms | `TestInitialismsKeepOneCase` | `URL` or `url`, never `Url`, in every name |
| Underscores | `TestNamesHaveNoUnderscores` | MixedCaps, but a test's, a benchmark's, an example's or a fuzz target's name |
| Package names | `TestPackageNamesAreOneLowerCaseWord` | one lower-case word; with Best Practices' Util packages, never `util`, `utils`, `helper`, `helpers`, `common`, `misc`, `base`, or `shared` |
| Constant names | `TestNoConstantHasAKPrefix` | no `k` prefix |
| Getters | `TestGettersHaveNoGet` | `Counts`, not `GetCounts` |
| Package vs. exported symbol name | `TestNoExportedNameRepeatsItsPackage` | no `queue.QueueItem`, and `New`, not `queue.NewQueue` |
| Doc comments | `TestDocCommentsStartWithTheirName` | every top-level exported name has one, a sentence that starts with the name |
| Package comments | `TestEveryPackageHasOnePackageComment` | one per package, `Package name …`, or for a program one that names the binary |
| Named result parameters | `TestNoNakedReturnInALongFunction` | a naked return only in a function of up to 25 lines, the module's measure of small |
| Import grouping | `TestImportsAreGroupedStandardFirst` | the standard library, then the rest, then generated Protocol Buffer packages, which may also sit among the rest, then side effects, a group each |
| Import renaming | `TestNoImportIsRenamedButForACollision` | renamed only for a collision, a path like `v2` that doesn't say the name, a generated Protocol Buffer package's name without underscores and ending in `pb`, such as `foosvcpb`, or a name ending in `pkg` that keeps clear of a local variable's, such as `urlpkg` |
| Import "blank" | `TestBlankImportsAreForMainsAndTests` | only a main package or a test, but `embed` beside `//go:embed` |
| Import "dot" | `TestNoDotImports` | never |
| Error strings | `TestErrorStringsAreLowerCaseAndEndBare` | lower case, unless a proper noun, an acronym or a name starts them, and no closing punctuation |
| Indent error flow | `TestNoElseAfterAReturn` | no `else` after a branch that returns |
| Don't panic | `TestOnlyMainPanics` | a library returns its errors |
| Function formatting | `TestSignaturesKeepToOneLine` | a signature on one line, and a long one becomes an option struct |
| Conditionals and loops | `TestConditionsKeepToOneLine` | an `if`, a `switch` and a `case` on one line each, with their parts as locals when long |
| `switch` and `break` | `TestNoBreakEndsASwitchCase` | no bare `break` closing a case |
| Use any | `TestAnyForTheEmptyInterface` | `any`, never `interface{}` |
| Must functions | `TestMustIsForStartup` | a `MustXxx` only as the program starts: a package-level value, `init` or `main` |
| Contexts | `TestAContextComesFirst`, `TestNoContextIsKeptInAStruct` | a context is the first parameter, and no struct keeps one |
| Flags | `TestFlagsAreForMains` | only a main package defines flags |
| crypto/rand | `TestNoMathRand` | no `math/rand` or `math/rand/v2`, anywhere |
| Test helpers | `TestHelpersCallHelper` | a helper that fails the test itself calls `t.Helper`, and takes its `*testing.T` first, or after a context |
| Subtest names | `TestSubtestNamesHaveNoSlash` | no `/` in a subtest's name |

## Best Practices

| Section | Test | Holds |
|---|---|---|
| Shadowing | `TestNoNameHidesAnImportOrABuiltin` | no name in a function takes an import's |
| Placement of %w in errors | `TestWrappedErrorsComeLast` | `…: %w` last, or a sentinel first, as `%w: …` |
| Initialization | `TestNewVariablesAreDeclaredShort` | `x := v`, not `var x = v` |
| Global state | `TestNoLibrarySwapsAPackageVariableInItsTests` | a library's tests replace no package-level variable |
| Don't call t.Fatal from separate goroutines | `TestNoGoroutineFailsTheTest` | no goroutine a test starts stops it |

## The module's own

- **Programs:** `TestEveryProgramStartsWithAContextAndNoShell` refuses an
  `exec.Command`, which can't be stopped, and an `exec.CommandContext` that
  starts a shell (`sh`, `bash`, `zsh`, `dash`, `/bin/sh`, `/bin/bash`,
  `/bin/zsh`, or `/usr/bin/env`), which would
  parse a command line of its own. It finds `os/exec` under any name a file
  imports it as. When it came in, it found three: the editor `edit` opens,
  and `launchctl` and `osascript` in `start`.
- **File size ceiling:** `TestNoSourceFileExceedsMaxLines` enforces a hard
  upper bound of **1,000 lines** on every non-test Go source file in the
  repository (`sources(t)`), forcing decomposition into cohesive sibling files
  by responsibility before monoliths can regrow ([Go conventions](/standards/go-conventions.md)).
  `*_test.go` files and files carrying a standard `// Code generated ... DO NOT EDIT.`
  header (`ast.IsGenerated`) are exempt.
- **Stricter than the guide,** where its reason reaches further:
  - no name hides a builtin either, `min`, `real` or `copy`, for the reason
    the guide gives for an import, and in no scope, where the guide allows a
    very small one;
  - a receiver is one or two letters, which the guide says it usually is;
  - no `math/rand` at all, where the guide forbids it for keys: a prompt's
    fence and a key are alike easy to take for throwaway;
  - `TestErrorValuesAreNamedErr`: an error value is `ErrXxx`, or `errXxx`
    unexported, as the standard library's are, which Best Practices' sentinels
    follow.
- **One departure:** flags use hyphens, `--shared-user`, where the guide
  prefers underscores. They are typed beside git's, gh's and agy's.

## What else holds the guide

- `gofmt -s` holds the formatting sections: indentation, braces, and the
  repeated type names of Literal formatting.
- `go vet` holds unkeyed fields of another package's structs, a format's
  verbs against its arguments, a copied lock, and a context's lost cancel.
- Review holds the rest: names that say what they are and are as long as
  their scope, comments that explain why, failure messages that name the
  function and its input and give what it got before what was wanted,
  option structs over long lists of parameters, and no assertion helpers
  ([Code review](/tooling/code-review.md)).

*Why tests and not a linter:* a test over the parser's tree needs nothing
the standard library doesn't have, so the gate stays the go command alone,
and it names the guide's own sections, with the module's rules beside them.
When the pass came in, the code was changed to pass them: error formats that
wrapped before their end, conditions broken over lines, a long signature,
imports out of their groups and missing doc comments among them.
