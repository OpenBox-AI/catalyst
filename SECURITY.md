# Reporting a security issue

1. **Keep the report private.** Email **contact@openbox.ai** with the subject **OpenBox Shift-Left security report**, or use the [OpenBox contact page](https://www.openbox.ai/contact). Name the affected component and ask for a private channel. Leave credentials, exploit details, customer data and session transcripts out of the initial message and all public issues.
2. Once a private channel is available, send the release or commit, OS, coding tool, mode (Personal or Organization), and affected component. Include minimal steps with synthetic data, what you expected, what happened, and the impact.
3. If a credential was exposed, revoke or rotate it with the issuer. Removing it from a post leaves it valid.

## Scope and current behavior

Identify whether the issue affects the CLI, desktop app, organization service or model provider. Say which build you tested. A development build can behave differently from a signed release.

Check [data and privacy](docs/data-and-privacy.md), [credential storage](docs/credentials-and-secrets.md) and [provider coverage](docs/coverage.md) for the relevant boundary. Local history and CLI credentials are plaintext, redaction can miss secrets, and the machine owner can modify local protection.
