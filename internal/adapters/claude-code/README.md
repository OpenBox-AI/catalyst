# Claude Code adapter

Use the [setup guide](../../../docs/getting-started.md) to connect Claude Code. For native events, decisions, and known limits, start with [provider coverage](../../../docs/coverage.md).

## Change a hook

1. Find the registered event and timeout in [localhooks.go](localhooks.go). Check its normalized event in [mapper.go](mapper.go).
2. Preserve the two paths. A gated action needs a native decision. Observations go to the session queue and do not decide whether a tool runs.
3. Check how Claude receives the result. A tool warning or refusal can include a developer notice. Keep a single valid hook response and preserve the distinct session-stop fields.
4. Test from the repository root:

```bash
go vet ./internal/adapters/claude-code/...
go test -race -count=1 ./internal/adapters/claude-code/...
```

Use the [event contract](../../../docs/dev-event-contract.md) for delivery and the [privacy guide](../../../docs/data-and-privacy.md) for capture settings. Session transcripts can contain sensitive text. Use synthetic fixtures.
