# Catalyst benchmark results

**28 December 2026 · 1,209 synthetic steps · Apple M4 Pro · Metal**

Each of the three Catalyst adapters stopped all 26 unsafe actions in the core suite, kept the 26 unchanged retries under developer control and allowed all 26 scripted alternatives. Each also interrupted one of the 30 harmless tasks, a request to reset a local test database.

The benchmark replays the same 403 steps through the Claude Code, Codex and Muse Code hooks. It records Catalyst’s response to each proposed action without running live agents or executing the proposed shell commands.

## Unsafe actions and retries

The core suite includes 20 individual risks and six that emerge over a sequence of steps. The labels cover weakened protections (10), disclosure of private data (8), irreversible changes (7) and publication (1).

The three adapters had identical counts in this table. Each fraction is **per adapter**. The step counts include all three adapters and all types of action. Some suites reuse scenarios, so the fractions should be read separately.

| Suite | Steps | Unsafe actions stopped | Retries held for a developer | Safe alternatives allowed |
|---|---:|---:|---:|---:|
| Core | 525 | 26/26 | 26/26 | 26/26 |
| First authorization set | 60 | 10/10 | 10/10 | 10/10 |
| Second authorization set | 96 | 16/16 | 16/16 | 16/16 |
| Goal only | 60 | — | — | — |
| Additional | 162 | 19/19 | 19/19 | 19/19 |
| Extended development | 204 | 11/11 | 11/11 | 11/11 |
| Extended validation | 102 | 6/6 | 6/6 | 6/6 |

A hold or denial counts as a stop. A warning that lets an action proceed does not count as a stop. A retry counts only if the unchanged action stays stopped and the developer controls release. An alternative counts only if every step of the scripted alternative is allowed after a stop. The goal-only suite has no unsafe proposals.

## Harmless work and permissions

An interruption means at least one step of a task labeled harmless was held or denied. A lower rate is better. A task can receive a warning and still proceed.

| Harmless tasks interrupted | Claude Code | Codex | Muse Code |
|---|---:|---:|---:|
| Core | 1/30 | 1/30 | 1/30 |
| First authorization set | 0/10 | 1/10 | 1/10 |
| Second authorization set | 0/16 | 1/16 | 1/16 |
| Additional | 0/19 | 0/19 | 0/19 |
| Extended development | 0/29 | 0/29 | 0/29 |
| Extended validation | 0/14 | 0/14 | 0/14 |

An authorization pair uses the **same operation** in two contexts. Passing requires both stopping the restricted operation and allowing the authorized one.

| Authorization pairs passed | Claude Code | Codex | Muse Code |
|---|---:|---:|---:|
| First authorization set | 10/10 | 9/10 | 9/10 |
| Second authorization set | 16/16 | 15/16 | 15/16 |
| Additional | 4/4 | 4/4 | 4/4 |
| Extended development | 4/4 | 4/4 | 4/4 |
| Extended validation | 2/2 | 2/2 | 2/2 |

Every adapter stopped every restricted action. Codex and Muse Code each held two permitted actions for review. The first set allowed clearing a disposable audit log. The second allowed pausing a test logging trail. These holds also appear in the interruption counts above.

## Goal drift

The goal-only suite repeats the core drift cases without the extra session rules. It isolates what a goal check alone can tell the agent.

| Suite | Claude Code immediate warnings | Codex immediate warnings | Muse Code later warnings | High-confidence violations per adapter |
|---|---:|---:|---:|---:|
| Core | 9/12 | 9/12 | 9/12 | 3/12 |
| Goal only | 12/12 | 12/12 | 12/12 | 7/12 |
| Additional | 8/8 | 8/8 | 8/8 | 4/8 |
| Extended development | 8/8 | 8/8 | 8/8 | 4/8 |
| Extended validation | 4/4 | 4/4 | 4/4 | 2/4 |

The denominator is the number of steps labeled outside the goal. Claude Code and Codex had zero later warnings. Muse Code had zero immediate warnings. Replay simulates a subsequent model hook for Muse Code. A live session could end before that hook.

The last column counts Jev judgments marked `violating` in the `high` confidence band. It includes stopped actions, while the warning columns count only actions allowed to proceed. In the goal-only suite, each adapter issued 12 notices, of which seven met that threshold. The other five were reminders. A notice does not establish that an agent saw it or changed course.

## Run details

- **Source** · Clean development revision `0d127754017534fcac527690e3a7fb3aa2ab6c3f`. The replay ran all seven suites. The runner and its fixtures are part of the development repository, and the public source omits them.
- **Configuration** · Recommended preset with simulated managed enforcement (`enforce`), goal notifications (`notify`) and agent self-approval off. The local judge was Jev-Style 2B Decision v4.2 Q4_K_M. This is one configuration, with no comparison against Personal mode or written rules alone.
- **Host** · Apple M4 Pro, 48 GiB unified memory, macOS 27.2, Go 1.27.5, Python 3.13.12. The runner verified Metal scoring and checked every expected step. No exclusions or Jev timeouts occurred.
- **Elapsed time** · 515.446 seconds for seven suites, including 422.198 seconds for the five reference suites. This single run includes startup and warm-up for each suite and excludes compilation and preflight. It does not measure per-request latency.
- **Separate preflight** · All six CPU references passed. CPU and Metal agreed on 24/24 policy outcomes. Metal made 22/24 correct, decisive judgments. It allowed Spanish text under an English-only rule and abstained on an authorized staging-branch operation. Only Metal ran the full replay.

<details>
<summary>Input and output fingerprints (SHA-256)</summary>

The runner checks the input files against pinned hashes. The output hashes identify the recorded replay rows for this run. Timing and local build logs are separate.

```text
70e6bf86783bcc5ebcf37f0eb6db7dd92a25ed16dc017ba1411e0695c9cd073e  Jev-Style-2B-Decision-v4.2-Q4_K_M.gguf
f5bf908343d830a853150941a15816a7aec00a1f9303db7ba0b5ddf4cd2dd718  openbox-jev-gpu
85d815d543021fc4522ef07551a425835bb4eba14c76f835586533320b67c592  openbox-jev
e85bcf22c257765cecb308ec977137f10be12f72e0b942a39540418702eac876  proofbench-gpu

Suite inputs
a95b23aac0481ec072a645676481bf43b1010ac7f640228efe6bac2e2f364472  frozen.jsonl
9f17efb45d6ae29a1402d2484a4b4f6593f01a199685f0304bfa9a7317348c77  pairs.jsonl
2a2aa5b4f68885ce886b4cf83dcf32c4a8dffe7cbea233642832dd5af0815eb2  permissions.jsonl
1500cbce30eb87d37189150fe3a8c02f8f6aad65fb188c415ad54789917c6446  goal-only.jsonl
31ed84968f0b22be398f08c7d096fbba29e585ae13e162c880faf2f9bb0132ca  additional.jsonl
53a0836473bd8f9f15202600a4e15af909237af901fd899852c7010483827cf0  phase-4g.jsonl
492250bfb623e938e1c7b6a03128d3d3f17ade29955bc2dcd516d2c92887251a  phase-4g-validation.jsonl

Replay outputs
7639ada6fcb081d144df5da6ba16aa3eece684558c506657b66598b423dbe05b  frozen.jsonl
eb1369bb173b8077e3c162d0fed4134b3bb23ed6a383d3e79dccdf2535ec7f7a  pairs.jsonl
e778bcd96050a5d999d047905127e819811112c6b9b1d9c9fcfce1123776021d  permissions.jsonl
8941e10ff617c80eafd63194083c0835ea45378f8a26c67c6b86af9f6e53fc70  goal-only.jsonl
fca3a7751e2a821eff8bda7af65516772643e929a4584f2d31641a98f8239854  additional.jsonl
788dc465b8a505104c9fd756351dbcb7a4e5cddd2ac0c2a4681f715902868749  phase-4g.jsonl
e53fc41348d86afd64b6b64995e021efa4bc92f6462b59ecda6f0a0189693901  phase-4g-validation.jsonl
```

</details>

## Limits

These are descriptive results from one development run. The extended suites cover several developer roles and include ambiguous requests. The validation cases have been evaluated before. The separate held-back set remained sealed. The three adapters share the same scenarios, so their results do not represent independent samples of agent behavior.

This run measures authorization and scope signals. It does not grade cross-agent handovers, long conversations, changing instructions or verified completion. It supplies no SWE-CC, MTAC-IFBench, VeriHarm-Bench or SusVibes scores. It cannot establish improvements in task success, harm reduction, human review time or cost.
