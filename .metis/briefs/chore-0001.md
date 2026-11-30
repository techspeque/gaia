# chore-0001 — CI on pull requests to main only; docs-only changes skipped

- **Type:** chore | **Risk:** low | **Priority:** p1
- **Coder:** claude-code/opus-5-5 | **Date:** 2026-11-30
- **Plan:** .metis/plans/phase-0-plan.md Workstream 0.8: Release pipeline and install script

This brief was written for the coder by the operating session on the
Human's instruction (2026-11-30). Follow it. The coder may amend
`owned_paths` where a document or test turns out to state the old
behaviour, and fills in the Report. The same change is made in Ship (its own chore-0001, which also moves its fuzz run to a weekly workflow; Gaia has none),
so keep the two workflows alike where they can be.

## Goal

Fewer workflow runs, decided by the Human on 2026-11-30 because CI on
every push and again after every merge was slowing the work down. macOS
stays: no macOS job or build is removed or changed.

## What is decided

| Area | Before | After |
|---|---|---|
| CI trigger | every push to `main`, `feature/**`, `fix/**` | pull requests to `main` only |
| Changes to documents only | full CI | no CI run |
| After a merge to `main` | full CI again | nothing; the release workflow checks the tagged commit |
| Release candidates and releases | unchanged | unchanged, macOS jobs included |

Details:

- `ci.yml` runs on `pull_request` with `branches: [main]` and on nothing
  else: no `push` trigger, so nothing runs on a work branch without a
  pull request and nothing runs on `main` after a merge. The concurrency
  group is per pull request, cancelling a superseded run.
- "Documents only" is `paths-ignore` on that trigger: `.metis/**` and
  Markdown files. **Exception, to be found by the coder:** a document a
  test or check reads must still trigger CI. List which tests and checks
  read which documents, leave those documents out of `paths-ignore`, and
  say in the Report what is ignored and what is not, and why.
- The jobs themselves, their names and their steps do not change.
- `release.yml`'s triggers, guard, builds, macOS jobs, signing and
  publishing are unchanged.
- Documents that say "on every push" (README platform table,
  CONTRIBUTING, the release document) say what is true now. If an ADR
  rule states the old behaviour, amend its text and mark it "Amended by
  the Human on 2026-11-30", as the earlier amendments in ADR-0012 do; do
  not change what any other rule requires.

## Declared file scope

- **owned_paths:**
  - .github/workflows/ci.yml
  - README.md
  - CONTRIBUTING.md
  - .metis/adr/0012-open-source-distribution.md
- **read_only_paths:** everything else

No product code changes. A test that asserts the old triggers is updated
with them; add its file to `owned_paths` first.

## Definition of Done

1. `ci.yml` triggers on pull requests to `main` only, ignoring
   document-only changes as above, with the exception list justified.
2. No run on a push to any branch, `main` included.
3. Every macOS job and build that exists today still exists, unchanged.
4. The documents state the new behaviour; nothing still says "every push".
5. Workflow files are valid: checked with `actionlint` if it is
   installed, otherwise by a YAML parse and a careful read, and the
   Report says which.
6. `make verify` passes.

## Test plan

Workflows cannot run before the merge. The evidence is: the YAML is
valid; the trigger block is quoted in the Report; and after this slice's
own pull request is opened the operating session confirms one CI run
started for it and none for the branch push.

## Out-of-scope touches

None.

## Report

Files changed: `.github/workflows/ci.yml`, `README.md`, `CONTRIBUTING.md`.
`.metis/adr/0012-open-source-distribution.md` is unchanged: none of its
rules states a CI trigger (rule 3 is about releases and is unchanged).

Trigger block, as committed:

```yaml
on:
  pull_request:
    branches: [main]
    paths-ignore:
      - ".metis/**"
      - AGENTS.md
      - CLAUDE.md
      - OVERVIEW.md
      - testdata/contract/README.md
      - testdata/usage/README.md

concurrency:
  group: ci-${{ github.event.pull_request.number }}
  cancel-in-progress: true
```

There is no `push` trigger. Jobs, job names, steps and `release.yml` are
untouched, so every macOS job and build is unchanged.

Documents read by tests or checks, which therefore still trigger CI:

- `README.md`, `SECURITY.md`, `CONTRIBUTING.md` and everything under
  `docs/`: `docs_test.go` (`TestDocsHoldNoRealIdentifiers`) reads each one.
- `docs/contracts/launcher-v1.md`: `internal/core/exitcode_test.go` also
  reads it.

Ignored: `.metis/**` (no test reads the repository's `.metis/`;
`cmd/gaia/metis_test.go` builds its own in a temp dir), and `AGENTS.md`,
`CLAUDE.md`, `OVERVIEW.md` and the two testdata READMEs (comments
mention them, but no test reads them). The Markdown files are listed by
name, not as `**.md`. `paths-ignore` cannot take exceptions (`!` only
works in `paths`), so a new Markdown file triggers CI until someone adds it here.

Validation: the session could not run `actionlint` or a YAML parser
because the permission mode blocked them. Checked by a careful read:
indentation, list syntax and the `${{ }}` expression. The
operating session should run `actionlint` if it is available.

Wording: "CI green" in CONTRIBUTING's release steps now means the merged
pull request's CI, because no run happens on `main` after a merge. A
search for "every push" in README, CONTRIBUTING, docs/, .github/ and the
ADRs finds nothing.

### Reviewer validation

Reviewed all four slice commits, including the seed commit. `metis log
chore-0001 --validate -o json` passed. `actionlint` is not installed;
Ruby's YAML parser successfully parsed both workflow files, followed by a
manual read of the trigger, path filters and concurrency settings.
`metis verify --post --slice chore-0001 --force` passed independently.
The operating session's post-PR run confirmation remains the follow-up
specified in the Test plan.

1. Behavioral correctness — PASS: main-targeted PRs only, explicit document exclusions and per-PR cancellation (`.github/workflows/ci.yml:10-26`).
2. Security and authorization correctness — PASS: read-only contents permission and checkout without persisted credentials (`.github/workflows/ci.yml:21-22,34-36`).
3. Scope discipline — PASS: commit validation passed; implementation touches only declared paths (`.metis/briefs/chore-0001.md:48-55`).
4. Test sufficiency — PASS: YAML parse and independent forced verification passed; tested documents remain included (`docs_test.go:53-67`, `.github/workflows/ci.yml:13-19`).
5. Architectural fit — PASS: existing verify job and release boundary preserved; only trigger and concurrency behavior changed (`.github/workflows/ci.yml:28-62`, `CONTRIBUTING.md:24-29`).
6. Maintainability — PASS: filter rationale and updated CI behavior documented (`.github/workflows/ci.yml:3-9`, `CONTRIBUTING.md:17-24`).
