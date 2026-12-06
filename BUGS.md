# Known issues and deferred work

Findings left open after a stage's review rounds, to be fixed later. Each entry: id, severity, location,
scenario and the suggested fix.

## Slow tests

### B-001 — Two packages exceed the default ten-minute test timeout on a loaded machine

- Severity: low (no wrong result; blocks local verification and release tooling under load).
- Location: `fieldmask/update` (`TestDeferredPlanEquivalence`, `TestProtectedUpdateEntryPoints` - large
  generated matrices) and `filter` (`TestEvaluator_DataBudgetSharedPaths`, a single test that ran for 9m49s).
- Scenario: `make coverage` (`go test -race -shuffle=on -covermode=atomic -coverpkg=./...`) on a machine with a
  load average around 150 (2026-11-29): both packages hit `panic: test timed out after 10m0s`. With the
  timeout raised to 90 minutes they pass. On an idle machine and on CI they finish in time.
- Suggested fix: measure where the time goes with `-coverpkg=./...` and the race detector; split the generated
  matrices into parallel subtests with bounded size, make the data-budget test build its fixture once, and
  consider a short mode for the exhaustive matrices. Do not reduce what is covered.

## Update mask JSON path names (v0.3.0 review leftovers)

### B-002 — Error wrapping differs when WithJSONPathNames is enabled

- Severity: low (the refusal itself is correct; only the error type or nesting differs).
- Location: `fieldmask/update` - `Spec.ValidateResolved` and the `Patch.Run` write-normalizer error path.
- Scenario: with `update.WithJSONPathNames(true)`, refusals from `ValidateResolved` change their error type
  even for masks that contain no JSON-spelled segment, for an omitted mask and for `"*"`; and
  `WithWriteNormalizer` errors gain a nested `updateMask` `*MaskPathError` wrapper even for declared-name
  masks. Callers that match these errors with `errors.As` see a different chain depending on the option.
- Suggested fix: translate provenance only when a path was actually written with a JSON name, so that the
  option changes nothing for declared-name, omitted and wildcard masks; add tests for those branches.
