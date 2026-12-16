# ATR oracle runbook

Regenerate the expected verdicts for the Go port when the [vendored ATR version](../../../third_party/atr/SOURCE) changes. You need Git, Docker and a network connection for setup.

## Steps

1. From the repository root, run the generator. It replaces the two oracle JSON files for the pinned tag. If you set `ATR_ORACLE_DIR`, use a dedicated scratch directory. The script recreates it.

   ```sh
   tag=$(sed -n 's/^tag=//p' third_party/atr/SOURCE)
   sh third_party/atr/oracle/run.sh "$tag"
   ```

2. Check the exit status before using the results. The [script](../../../third_party/atr/oracle/run.sh) verifies the upstream commit, then builds in Docker with install scripts disabled. The verdict run has no network and reads the checkout read-only. Never run upstream code on the host.
3. Review the generated files before committing them.

   ```sh
   git diff --stat -- third_party/atr/oracle/
   ```

Some upstream test cases fail. The generator checks that its pass and skip counts **match upstream** for wide-mode positive and negative cases. A mismatch stops the copy. The commit timestamp and base image digest make repeat runs reproducible while the inputs are unchanged.

## Oracle format

`{"header":{tag, commit, node, image_digest, generated_at, cases, rows, atr_test:{totalTests, passed, failed, skipped}, self_check:{passed, skipped, equal}}, "rows":[…]}`,
one row per line, two rows per case (`wide`, `runtime`), rules sorted by id and cases in file order:

`{rule_id, case: "tp:<i>"|"tn:<i>"|"ev:<i>", mode, expected, evaluable, triggered, evaluate:{<event_type>: bool}, skill, event_digest:{<event_type>: sha256 hex}}`

- `expected`: true for a true positive, false for a true negative, and an evasion test's own `expected`.
- `evaluable`: false for `method: behavioral` rules and for withheld source types, exactly the rules
  `atr test` skips; their rows carry digests but no verdicts.
- `wide` is what `atr test` runs: `evaluate` over `buildEventFromTestCase(tc, rule)` and `skill` over
  the `caseMatches` document. `runtime` evaluates each of the 7 event types with the runtime field set
  and `skill` over the `caseMatchesAtRuntime` document. `triggered` is any of them. The generator
  re-checks each row against upstream's `caseMatches` and `caseMatchesAtRuntime` and stops on a
  disagreement.
- `event_digest` is sha256 over `type NUL content NUL join(sorted(key \x01 value), NUL)` (UTF-8), so a
  Go harness port can tell a harness difference from an engine difference.

The held-out file has the same row shape plus `variant` and `field`: 20 tp/tn cases per rule category
(200), chosen by `sha256(rule_id|case)`, each run in three variants of its primary text field: NFKD, padded
with about 1 KiB of CJK and accented text on each side, and a 120,000-byte long form. The header
records the pad and filler text, so the Go side regenerates the same inputs. Regexp2 parity is scored
on evasion tests and this set, never on the tuning rows.
