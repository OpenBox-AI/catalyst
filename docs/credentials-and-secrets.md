# Credentials and secret detection

1. Use `openbox doctor` to inspect the active identity and credential source.
2. Use the [personal vault](#the-vault-keeps-your-accounts-secrets-in-the-keychain-macos) when an agent needs temporary access to an account.
3. If a credential reaches a prompt, command, report or transcript, assume it might have been seen. Rotate it at its issuer. Redaction cannot revoke a secret.

## Where credentials live

| Location under Catalyst home | Contents |
|---|---|
| `.env` | Your saved organization login refresh token |
| `<tool>/.env` | That developer agent's API key and workload private key |
| `<tool>/workload-token.json` and `<tool>/workload-token.json.ci` | Separate short-lived access token caches for enrollment and CI |
| `dev.json` and `<tool>/dev.json` | Organization, endpoint or agent coordinates and settings |

On macOS, a release install encrypts the login, API keys, workload keys and cached
tokens in these files. On Windows and Linux, and in a development build, the
login and keys are plaintext. `openbox doctor` shows which applies to the login. Muse keeps its own provider credentials separately.

### What protects them

**macOS.** The encryption key comes from Catalyst's approval key in the Keychain,
which only Catalyst's signed programs can read without a prompt. Another program
that runs as you can copy the files but cannot use the values. After an update,
Catalyst encrypts existing files once its hooks run the new version. If the
approval key is removed or replaced, sign in with `openbox auth` and connect
each tool again. An older Catalyst version cannot read the encrypted files. If
the login Keychain is locked, as in some remote sessions, Catalyst cannot use the
credentials until it is unlocked. Encryption does not remove copies made before
it, such as backups.

**Windows and Linux.** On Linux the files have owner-only permissions. Any process
running as you can read them.

On every system, Catalyst's hooks refuse a governed agent's file tool or shell
command that names one of these files, or that searches or copies the Catalyst
home or a folder above it, such as your home folder. A search is allowed when it
cannot reach these files, for example `rg` without `--hidden`, one limited to a
code type such as `rg -t go`, or `grep -r --exclude-dir=.openbox`. A link that
the same command creates is followed.
That is a check of what the call says, not isolation: a program the
agent runs can still work out the path and read them. On Windows the Unix mode bits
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

On macOS and Windows, the first organization login may require administrator
approval to prepare the protected signing key. Verify the organization and both
addresses before confirming. If an enrollment is missing or no longer verifies,
follow the [re-enrollment steps](../deployments/managed/README.md#organization-destinations).
Existing credentials stay offline until the deployment can be verified.

Exporting a URL alone cannot redirect a stored identity. On an enrolled
account, and on one with a personal install, managed hooks also ignore an
exported identity, a moved `OPENBOX_HOME` and moved state folders. An administrator can
[allow them](../deployments/managed/README.md#environment-overrides). Without a stored
install, a complete CI identity provides its own agent ID, API key and
workload signing key. It can affect **every** connected tool. Keep it scoped to the intended job. The saved
login is read only from the organization-level file. Never paste its value into a
command, issue, transcript or diagnostic report.

### Leftover temp files

An interrupted credential write can leave a temporary file, on some systems in plaintext, beside the
original. The [uninstaller](operations.md#uninstall) removes these files.

## The vault keeps your accounts' secrets in the Keychain (macOS)

1. Add a personal account in **Vault**. Its underlying secret is kept in the macOS Keychain.
2. Have the agent request a grant and state its purpose. Review the account, scope and duration in Desktop.
3. Approve with Touch ID or your password. Inspect or revoke the grant after the task.

Use an absolute HTTPS address for an API key, GitHub App or AWS STS endpoint.
A port and path prefix are allowed. Omit credentials, queries and fragments.
Leaving the GitHub or AWS address empty uses the provider default. Enter the
final address directly because Vault does not follow redirects. If a saved
address fails validation, correct that account in Vault. Other accounts remain
available.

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

The optional macOS relay requires a device-bound Secure Enclave key and SSL-only
administrator trust. The administrator-owned launcher passes the protected key
reference to the signed Relay worker. Keep this reference out of backups. If
protected signing is unavailable, leave Relay off. Hooks and telemetry are independent.

The Relay certificate lasts one year and is valid only for the hosts approved for
your connected agents, so its key cannot impersonate any other site. In the last 30
days, `openbox relay` and `openbox doctor` ask you to renew it.

Older releases stored an account-readable private key in Catalyst home. Approve
retirement only for fingerprints you recognize. Never copy the old key to a new
installation. Removing the file alone leaves any copies useful wherever the old
root is trusted. Run `openbox relay disable` to retire old trust without enabling
Relay. Review any remaining user or managed trust with your administrator.
See [Relay recovery](operations.md#the-relay-is-optional-macos).

On Windows and Linux no setup trusts or routes to the relay. A developer who runs
`openbox transport` by hand gets a certificate valid for two years with no limit on
host names, so its private key can impersonate any site to a program that trusts
it. Catalyst refuses the key when another account can read it.

## Secret detection stays local

Catalyst scans eligible content on-device for recognizable credential shapes
and values in sensitive contexts. Ordinary reporting uses redaction where
configured. [Gated shell and MCP inputs](data-and-privacy.md#what-an-enforced-call-sends)
have verbatim exceptions.

Secret detection defaults to on. A managed lock takes precedence. Otherwise,
`OPENBOX_SECRET_DETECTION=1` can turn detection on. False, empty and unrecognized
values are ignored. To opt out where policy permits, confirm the change through
`openbox config set`. Check `openbox doctor` for ignored overrides. Content capture
and the safety checks that can hold an action are separate settings.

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
