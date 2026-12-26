# Deploy Catalyst for Muse Code

1. Check the target OS. Windows uses a managed hooks file. On macOS and Linux, Muse's administrator policy cannot contain hooks and Catalyst uses the developer's settings. Check [fleet locations](../README.md#where-catalysts-hooks-go) before deployment.
2. Back up the target files. In [hooks.json](hooks.json), replace every `OPENBOX_BIN` with the absolute administrator-owned engine path. Keep the deny-only failure handlers. If you use a non-default Catalyst home, pass its absolute path with `--home` in every handler and successor. Muse can clear inherited environment variables.
3. Review [policy.json](policy.json). Keep credentials out of allowed environment names. Preserve other hooks and stricter existing policy.
4. From this template directory, validate against the installed Muse version:

```sh
muse config validate --plane policy --file policy.json
muse config status
openbox doctor
```

5. Deploy through MDM only after a native hook test on a pilot machine. Policy validation confirms the document's shape. A load probe shows that Catalyst ran, but cannot establish which file Muse loaded. The developer still needs a registered Muse identity.

Linux policy locations and Windows managed-hook loading require verification on the target installation. Local administrators retain control of the machine.
