# Mutation testing

> Fleet rule: model, property, fuzz and mutation testing (section 4). Tool: gremlins v0.6.0 with the repo's `.gremlins.yaml`
> (workers 1, timeout coefficient 30, thresholds `efficacy: 99` and `mutant-coverage: 99`, plain numbers, so the gate is live).

## What runs where

- **Every PR** (`mutation-fast` CI job, `make mutation`): one `gremlins unleash` per domain package, in a loop that stops at the
  first package below a threshold. The loop covers every class-A package (the four aggregates with a model-based test:
  `carrier`, `dockappointment`, `dockcalendar`, `dockplan`) and the class-B packages `dockbriefing`, `shared` and `standards`.
  Job timeout: 30 minutes.
- **Nightly / dispatch** (`mutation` CI job, `make mutation-full`): `gremlins unleash ./internal/domain`.

The model and property tests (`*Prop*`) run inside gremlins' test command (no build tags), at rapid's default 100 checks.
Every `TestXxxPropCoverage` test was run 300 times in a row at 100 checks without a miss, so it does not flake under gremlins.

## Per package (measured 2026-12-18, `go clean -testcache` first, private GOCACHE)

Killed / lived / not covered, test efficacy, mutator coverage.

| Package | Class | Before (origin/develop) | After (this branch) |
|---|---|---|---|
| `internal/domain/carrier` | A | 35 / 0 / 0, 100.00%, 100.00% | 35 / 0 / 0, 100.00%, 100.00% |
| `internal/domain/dockappointment` | A | 103 / 0 / 0, 100.00%, 100.00% | 103 / 0 / 0, 100.00%, 100.00% |
| `internal/domain/dockcalendar` | A | 99 / 0 / 0, 100.00%, 100.00% | 99 / 0 / 0, 100.00%, 100.00% |
| `internal/domain/dockplan` | A | 74 / 0 / 0, 100.00%, 100.00% | 74 / 0 / 0, 100.00%, 100.00% |
| `internal/domain/dockbriefing` | B | 6 / 0 / 0, 100.00%, 100.00% | 6 / 0 / 0, 100.00%, 100.00% |
| `internal/domain/shared` | B, D | 29 / 0 / 0, 100.00%, 100.00% | 29 / 0 / 0, 100.00%, 100.00% |
| `internal/domain/standards` | B | 7 / 0 / 0, 100.00%, 100.00% | 7 / 0 / 0, 100.00%, 100.00% |

Every package was already at 100% before this change, so no package needed new tests to pass the gate and none is left out of
the loop. The new model-based and property tests add independent oracles on top (they are what catches a wrong event payload, a
refusal in the wrong order or a broken Restore); the hand mutations listed in `PBT.md` ("Mutation checks") show each one fails
on a bug the older example tests did not all pin.

## Equivalent mutants

None: no mutant lived in any package.
