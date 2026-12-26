# Catalyst governance client

The shared client sends normalized developer events to Core. Start with the [event contract](../../docs/dev-event-contract.md) and [wire mapping](../../docs/mapping.md) before changing a payload.

## Follow one request

1. The adapter supplies the event and capture setting. Strip content when capture is off and redact eligible content before delivery.
2. The client obtains a workload bearer using the registered agent identity. Keep credentials out of payloads and logs. Refuse cleartext transport to non-loopback hosts.
   Cached tokens and bootstrap failures are scoped to the Core URL (including its path prefix), API key and workload public key. Older unbound records require fresh bootstrap. Core may specify a separate HTTPS issuer with the standard token endpoint. Bootstrap, exchange and Core requests never follow redirects.
3. Map the event to a supported Core wire type. A tool call's start and completion share an activity ID. A missing completion can be legitimate.
4. Preserve the event's idempotency key across retries. Deduplication also depends on the receiver. A timeout alone cannot tell you whether Core stored the event.

## Verify a change

From the repository root:

```bash
go test -count=1 ./internal/client/...
```

Check the serialized bytes and what the receiver accepts. [Contributor invariants](../../docs/contributor-invariants.md#event-and-delivery-contracts) explains failure handling, queue ordering, and HALT behavior.
