# Codex adapter

[Connect Codex](../../../docs/getting-started.md) · [Provider coverage](../../../docs/coverage.md) · [Managed fleet settings](../../../deployments/managed/)

## Change a hook

1. Start with the [mapper](mapper.go). Pair the beginning and end of a tool call using its native tool-use ID. Two identical shell calls can be different activities.
2. Check the native answer. Use the [coverage guide](../../../docs/coverage.md) for supported events, approval behavior, and limits. A successful telemetry delivery does not prove that Codex accepted a refusal.
3. Keep credentials out of hook registrations. [Managed installation](../../../deployments/managed/) uses the administrator-owned engine. The local account still controls its own session files.
4. Run from the repository root:

```bash
go test -race -count=1 ./internal/adapters/codex/...
go test -count=1 ./cmd/openbox -run Codex
```

## Trace a result

| Question | Evidence |
|---|---|
| Was a tool call recorded? | Match its activity ID in the [event contract](../../../docs/dev-event-contract.md). |
| Where did model-call content come from? | [Rollout reader](rolloutcontent.go). A telemetry count alone does not contain a prompt or response. Content capture governs eligible bodies. |
| Who made a commit? | [Lineage](../../../docs/lineage.md) explains the session trailer and the limits of attribution. |
| What is sent? | [Data and privacy](../../../docs/data-and-privacy.md) distinguishes content capture from FinOps accounting. |
