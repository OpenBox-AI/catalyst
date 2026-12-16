# Credentials and secret detection

1. Use `openbox doctor` to inspect the active identity and credential source.
2. Use the [personal vault](#the-vault-keeps-your-accounts-secrets-in-the-keychain-macos) when an agent needs temporary access to an account.
3. If a credential reaches a prompt, command, report or transcript, assume it might have been seen. Rotate it at its issuer. Redaction cannot revoke a secret.

## Where credentials live

| Location under OpenBox home | Contents |
|---|---|
| `.env` | Your saved organization login refresh token |
| `<tool>/.env` | That developer agent's API key and workload private key |
| `<tool>/workload-token.json` | Short-lived access token cache |
| `dev.json` and `<tool>/dev.json` | Organization, endpoint or agent coordinates and settings |

These files are plaintext. Muse keeps its own provider credentials separately.

### What protects them

On macOS and Linux the files have owner-only permissions. Any process running as
you, including your coding agent, can read them. On Windows the Unix mode bits
do not provide equivalent isolation. Protect backups as well as the live files.
A signed event establishes possession of a key, not who controlled the account.

### Your saved login

Run `openbox auth` in your own terminal to sign in. The CLI uses this login
for enrollment, and team presence and Team Vault can use it for authorized
requests. Team Vault device enrollment needs fresh sign-in. A grant request
and credential fetch each need the enrolled device's signature. Contact your
identity administrator to revoke a compromised login.

### When your agent is disabled

If `doctor` reports **DISABLED**, check the Developer role with your administrator
before replacing keys. Restoring that role can restore a current identity. A
legacy organization-key enrollment needs a new personal login and enrollment.

### Precedence

Agent credentials from environment variables override per-tool files and can affect
**every** connected tool. Keep CI identities scoped to the intended job. The saved
login is read only from the organization-level file. Never paste its value into a
command, issue, transcript or diagnostic report.

### Leftover temp files

An interrupted credential write can leave a plaintext temporary file beside the
original. The [uninstaller](operations.md#uninstall) removes these files.

## The vault keeps your accounts' secrets in the Keychain (macOS)

1. Add a personal account in **Vault**. Its underlying secret is kept in the macOS Keychain.
2. Have the agent request a grant and state its purpose. Review the account, scope and duration in Desktop.
3. Approve with Touch ID or your password. Inspect or revoke the grant after the task.

### What the vault protects, and what it does not

| Account | What reaches the command | What happens on early revocation |
|---|---|---|
| API key | Local proxy token | Proxy access ends. The upstream key stays with the lane. |
| GitHub App | Scoped installation token | The lane requests revocation at GitHub. |
| AWS role | Short-lived STS credentials | Already issued sessions last until expiry. |
| Login | Username and password | Change the password to invalidate what was disclosed. |

`openbox vault reveal` can put credentials into a transcript and needs separate
approval. Another same-user process may read a command's environment. Uninstall
leaves personal Keychain items. Remove accounts in Desktop first or remove the
`ai.openbox.vault` items in Keychain Access. [Team Vault](data-and-privacy.md#team-vault)
has a different account store and audit trail.

## The transport CA key is a credential too

Enabling the optional macOS relay trusts a local certificate authority in the
System keychain. Its private key under OpenBox home is readable by the same user.
The relay limits which hosts it decrypts, but the CA itself can sign for other
hosts. To remove the trust, run `openbox relay disable` and check the result.
If uninstall reports a trust-removal failure, follow its cleanup instructions.

## Secret detection stays local

OpenBox scans eligible content on-device for recognizable credential shapes
and values in sensitive contexts. Ordinary reporting uses redaction where
configured. [Gated shell and MCP inputs](data-and-privacy.md#what-an-enforced-call-sends)
have verbatim exceptions.

### What the scanner catches; and where it stops

A recognizable provider key or private key can be detected even in prose.
An unfamiliar token, password or confidential project name may look like ordinary
text. Inspect what you share. See the [credential coverage cases](../internal/adapters/claude-code/content_conformance_test.go).

## How Catalyst handles detected secrets

On governed Claude Code, Codex and Muse actions, a recognized secret or personal
data makes the body private for model scoring and platform evaluation, including
after a release. An outbound transfer can still be held. Its [reviewer](operations.md#agent-decisions-for-catalyst-denials)
sees the category and destination. Local findings record categories and fingerprints.
A clean result is no guarantee that the content is safe to send.

```sh
openbox doctor
openbox safety show --json
```
