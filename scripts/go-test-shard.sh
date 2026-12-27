#!/usr/bin/env bash
# Run one share of the race-enabled Go test suite, so CI can spread it across
# runners. The tests of cmd/openbox and of hookflow share package-level test
# seams and run one at a time, and internal/safety/atr replays large corpora, so
# these packages are split by test instead of by package.
#
#   scripts/go-test-shard.sh cli      INDEX COUNT   top-level tests of cmd/openbox
#   scripts/go-test-shard.sh hookflow INDEX COUNT   top-level tests of hookflow
#   scripts/go-test-shard.sh atr      INDEX COUNT   top-level tests of internal/safety/atr
#   scripts/go-test-shard.sh rest     INDEX COUNT   the other packages
#
# A fourth argument, `list`, prints the share instead of running it.
#
# INDEX counts from 1. The shares are worked out from the current tree each
# run and balanced by duration, so a new test or package always lands in
# exactly one of them.
set -euo pipefail
group="${1:?usage: go-test-shard.sh cli|hookflow|atr|rest INDEX COUNT [list]}"
index="${2:?shard index, from 1}"
count="${3:?shard count}"
mode="${4:-run}"
case "$mode" in run | list) ;; *) echo "unknown mode $mode: want list" >&2; exit 2 ;; esac
if ! [[ "$index" =~ ^[0-9]+$ && "$count" =~ ^[0-9]+$ ]] || ((index < 1 || index > count)); then
  echo "shard index must be between 1 and the shard count" >&2
  exit 2
fi
cd "$(git rev-parse --show-toplevel)"

# -race matters: the spool, the liveness registry and the findings cursor are
# all concurrently-written files with existing race tests. No -short: the
# tests that exec the real built binary pin the hook contract (exit 0, empty
# stdout).
#
# -count=1 is a CORRECTNESS flag, not a speed knob. A test's own file reads
# are tracked by the test cache; a CHILD PROCESS's are not, because they never
# reach the test log. internal/depguard's conformance closure guard shells out
# to `go list`, so a cached result could pass while the closure has changed.
flags=(-race -count=1 -timeout 30m)
by_test=(./cmd/openbox ./internal/adapters/common/hookflow ./internal/safety/atr)
# Its tests allow five seconds to end a command that runs away, so nothing runs beside it.
alone=internal/resources/manager

# Seconds a test or package takes with -race, longest first. Only the balance
# depends on these numbers: a name that is not listed still runs and counts as
# `other`, and a stale number only makes one share longer. The packages were
# measured on hosted Linux runners, the single tests with `go test -json` on an
# M-series Mac, so compare numbers only within a group. The four longest of
# hookflow slow down more on a busy Mac than the rest, so those are estimates
# from the totals of hosted shares.
seconds() {
  case "$group" in
    cli) cat << 'END'
other 0.3
TestSecretDetectionHookBinary 79
TestObservedWorktreeHookBinary 56
TestGatedVerdictWhileAFlusherHoldsTheStripeOnASlowEvent 50
TestNativeFirstChangeReminderDelivery 47
TestNativeCompletionReadiness 45
TestStoreStressHooksIngesterAndReader 42
TestPrivateProposalHookHistory 40
TestIndexParity 38
TestSessionStartReachesCoreFirstWithALiveFlusher 37
TestSystemScanAcceptance_CaseManifest 33
TestPersonalWarningsAndOrganizationBlocksRealBinary 30
TestOrganizationHookFaultOnClaudeCodeAndCodexBlocks 29
TestPIIEgressNativeHook 27
TestLocalTargetsThroughNativeHooks 26
TestObservedWorktreeRuleSets 23
TestCatalystNativeBaseline 20
TestCatalystExportedDirectoryHook 19
TestDesktopTransferSeparateHomeRoundTrip 18
TestDecisionsSecurityHookBinary 17
TestGatedVerdictWithinBudgetUnderBacklog 15
TestLinkedWorktreeCleanupHook 15
TestPromptSafetyHookBinary 15
TestMultiplayerRoomRealBinary 14
TestScopedTransferHookBinary 13
TestTimelineIntegrationBuiltHookToCLI 13
TestDesktopTransferRestoringOlderRulesNeedsConfirmation 13
TestNativeRuleCommandParity 12
TestNativeRuleHandoff 12
TestTimelineIntegrationPrivateShellCommand 12
TestNativeExplanationHandoff 11
TestNativeExtractionGapsStayInCoverage 11
TestStatusHookIndexMatchesTheTraceWalk 10
TestActivityMatrix 10
TestCatalystScenarioHookBinary 9
TestNativeEarlyWorkflowGuidance 9
TestSharedWorktreeRulesHookBinary 8
TestDoctorMusePolicyRow 8
TestDesktopTransferRestoreNeverArmsARule 8
TestScannerCLI_StartsStatusAndStops 8
TestTimelineJSONDocumentBudgetPreservesReferences 8
TestPersonalHookFaultOnClaudeCodeAndCodexAllowsSilently 8
TestDoctorMuseSaysWhyModelCallsAreNotRecorded 8
TestPowerShellCannotChangeOpenBoxThroughTheNativeHook 8
TestFinopsBacklogBlocksOnlyItsOwnSessions 8
TestDoctorMuseLoadProbeStates 7
TestDesktopTransferThroughProtectionPause 7
TestNativeStaleHandoffRecovery 7
TestStatusHookHistoryReadsPastTheBodies 7
TestGovernanceEvalMutations 7
TestGovernanceEvalNewRunAfterAHaltIsUnhaltedButCodexResumeStaysHalted 7
TestWindowsSignerPinLinksIntoTheWindowsCLI 7
TestLMSCompileOnlyStopsOnSupersessionOrRepeatedFailure 7
TestNativeRuleHandoffFileCorrection 6
TestATRCLI_TestPrintsThreePercentages 6
TestSessionOriginHookBinary 6
TestATRCLI_TestJSONShape 6
TestDesktopTransferAddingRulesAsksNothing 6
END
      ;;
    hookflow) cat << 'END'
other 0.2
TestRuleScopePilot 190
TestRuleScopeCases 130
TestEffectScopePilot 70
TestCatalystCorpus 40
TestAttendedSessionReadsTheRealProcessTree 22
TestIndependentRuleReplay 20
TestCatalystSessionCompletes 20
TestStepThatIsNotRecognisedNeedsTheDeveloper 18
TestCatalystBaselineScripted 18
TestGitStagingDuty 15
TestStopMessageStaysWithinItsTime 15
TestNoGoalYetLetsEditsThroughAndConstraintsStillApply 12
TestUnresolvedPlanLetsEditsThroughAndKeepsExistingRules 12
TestCatalystSubjectFitsItsBound 10
TestSnapshotNeverCoversADiscardTheRestOfTheCommandRedirects 10
TestNoticeTextInvariantsAtEveryBudget 9
TestSequenceIsHeldAndRouted 9
TestSnapshotCoversEveryDiscardItUndoes 9
TestPerCallSlowJudgeDoesNotDelayTheCall 8
TestGate_StripeHeldPastMaxStripeWaitSkipsTheDrainAndEscalatesPromptly 8
TestGate_MarkerPresentSkipsTheStripeWaitEntirely 8
TestCredentialReadWithANetworkEffectNeedsTheDeveloper 7
TestGate_UncontendedBacklogStillDrainsPastMaxStripeWaitWhenSlackAllows 6
END
      ;;
    atr) cat << 'END'
other 0.3
TestPrefilter_NoParityChange 64
TestParity_ScoresRegexp2OnEvasionAndHeldoutOnly 32
TestPanGuardLockedCorpora 18
TestRegexp2Windows_CorpusMatchesAcrossAnEdge 15
TestPanGuardRuntimeReference 13
TestPanGuardManualReference 10
TestScanCheckpoint_LargeCodeResultIsCovered 9
TestParity_ClassifiesMismatch 8
TestOverlayRulesStaySmallAndBlocking 7
TestCatalogue_LanesAgreeWithCompiled 6
TestOverlayTestCases 5
TestActionPolicyRequiresClassifiedToolCall 5
TestCoverage_CountsAtPinnedTag 5
TestHarness_DigestsMatchOracleSample 5
END
      ;;
    rest) cat << 'END'
other 4
internal/testrun 320
internal/readindex 270
internal/adapters/codex 220
internal/safety/settings 200
internal/adapters/claude-code 195
internal/adapters/common/git 180
cmd/openbox-git-action 150
internal/finops 140
internal/adapters/muse 125
internal/constraints 100
internal/checkcorpus 85
internal/datatransfer 70
internal/safety/proof/shell 55
internal/gateway 45
tools/atr-catalogue 45
internal/trace 40
internal/safety/proof/assemble 35
internal/safety/proxy 35
internal/safety/systemscan 35
internal/depguard 30
internal/safety/proof/facts 30
internal/safety/proof/pack 30
internal/cli/devicelogin 25
internal/lms 25
internal/adapters/common/safetyhook 20
internal/safety/proof/pwshscript 20
internal/safety/proof/rules 20
internal/safety/scanner 15
internal/snapshot 15
internal/cli/atomicfile 10
internal/resources/manager 10
internal/localcore/rulechoice 10
internal/timeline 10
END
      ;;
  esac
}

# Read names and print the ones in this share: longest first, each to the share
# with the least work so far.
share() {
  awk 'NR == FNR { seconds[$1] = $2; next } { print ($1 in seconds ? seconds[$1] : seconds["other"]), $1 }' <(seconds) - |
    LC_ALL=C sort -k1,1nr -k2,2 |
    awk -v count="$count" -v index_="$index" '{
      least = 1
      for (i = 2; i <= count; i++) if (load[i] < load[least]) least = i
      load[least] += $1
      if (least == index_) print $2
    }'
}

case "$group" in
  cli) pkg=${by_test[0]} ;;
  hookflow) pkg=${by_test[1]} ;;
  atr) pkg=${by_test[2]} ;;
  rest) pkg="" ;;
  *) echo "unknown group $group: want cli, hookflow, atr or rest" >&2; exit 2 ;;
esac
if [ -n "$pkg" ]; then
  # Listing builds the same race test binary the run below reuses.
  # Benchmarks only run with -bench, so they are left out.
  listed=$(go test "${flags[@]}" -list . "$pkg")
  all=$(grep -E '^(Test|Example|Fuzz)' <<< "$listed") || { echo "no tests listed in $pkg" >&2; exit 1; }
else
  module=$(go list -m)
  listed=$(go list ./...)
  split=$(go list "${by_test[@]}")
  all=$(grep -Fxv "$split" <<< "$listed" | sed "s|^$module/||")
fi
chosen=$(share <<< "$all")
if [ -z "$chosen" ]; then
  # Only a share count above the number of names leaves a share empty.
  [ "$count" -gt "$(wc -l <<< "$all")" ] || { echo "$group shard $index of $count is empty" >&2; exit 1; }
  exit 0
fi
if [ "$mode" = list ]; then
  echo "$chosen"
  exit 0
fi
mapfile -t mine <<< "$chosen"
echo "$group shard $index of $count: ${#mine[@]} of $(wc -l <<< "$all") entries"
if [ -n "$pkg" ]; then
  go test "${flags[@]}" -run "^($(IFS='|'; echo "${mine[*]}"))\$" "$pkg"
else
  # Compile first: a branch that changes much compiles for minutes, and that would
  # take the processor from tests that check how fast something happens.
  go test "${flags[@]}" -c -o /dev/null "${mine[@]/#/./}"
  failed=0
  others=()
  for p in "${mine[@]}"; do
    if [ "$p" = "$alone" ]; then
      go test "${flags[@]}" "./$p" || failed=1
    else
      others+=("./$p")
    fi
  done
  # go test starts packages in this order, so the long ones overlap.
  [ ${#others[@]} -eq 0 ] || go test "${flags[@]}" -p 2 "${others[@]}" || failed=1
  exit "$failed"
fi
