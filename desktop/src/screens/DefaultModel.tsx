import { useState, type ReactNode } from "react";
import { useCli, useDocument } from "../app-context";
import { isConfigGet, signInOf, type CheckerOption, type ConfigGetDoc } from "../cli/types";
import { PopUp, type PopUpItem } from "../ui/controls";
import { SettingRow } from "../ui/layout";
import { Card, ErrorNote, Spinner, ToolLogo, toolName } from "../ui/parts";
import { SignedOutAgentRow, useRecheckOnFocus } from "./AgentSignIn";

// How Settings and setup name the models and efforts `config get --checker-options` lists: one pop-up
// across every agent, each item "Model · Agent", valued "provider:model".

const CHECKER_OPTIONS_ARGS = ["config", "get", "--checker-options"];
const UNCHOSEN = "openbox:unchosen";

/** The saved default model as a pop-up value; "" when none is saved. */
function savedDefault(doc: ConfigGetDoc | null): string {
  const value = (key: string) => doc?.values.find((v) => v.key === key)?.value;
  const provider = value("inference.default.provider");
  const model = value("inference.default.model");
  return typeof provider === "string" && typeof model === "string" && provider && model ? choiceOf(provider, model) : "";
}

/**
 * Setup's Default Model step: the models the agents chosen in setup offer, each read from that agent's
 * own CLI on this Mac. An agent whose CLI is signed out offers none, so it gets a row with Sign in…;
 * signing in, or the window coming back to the front, reads the models again, as `rescan` does. `save`
 * checks the model works before it is kept (`config set` with `verify_inference`), at the agent's own
 * default effort. Nothing is read until the step is `shown`.
 */
export function useDefaultModelStep(agents: readonly string[], onSaved: () => void, shown: boolean): {
  picker: ReactNode;
  canContinue: boolean;
  busy: boolean;
  save: () => void;
  rescan: () => void;
  scanning: boolean;
} {
  const options = useDocument(shown ? CHECKER_OPTIONS_ARGS : null, isConfigGet);
  const cli = useCli();
  const [choice, setChoice] = useState<string | null>(null);

  const offered = (options.doc?.checker_options ?? []).filter((o) => o.available && agents.includes(o.provider) && o.models.length > 0);
  const items = modelItems(offered, { first: agents[0] });
  const saved = savedDefault(options.doc);
  const value = choice ?? (items.some((i) => i.value === saved) ? saved : "");
  // Every chosen agent that offers no models keeps a row saying why.
  const missing = options.doc ? agents.filter((a) => !offered.some((o) => o.provider === a)) : [];
  const optionOf = (agent: string) => options.doc?.checker_options?.find((o) => o.provider === agent);
  const signedOut = missing.filter((a) => signInOf(optionOf(a)?.sign_in) === "signed_out");
  const scanning = options.loading;
  useRecheckOnFocus(signedOut.length > 0, options.reload);

  async function save() {
    const split = splitChoice(value);
    if (!split) return;
    const [provider, model] = split;
    const efforts = offered.find((o) => o.provider === provider)?.models.find((m) => m.model === model)?.efforts ?? [];
    const effort = efforts.includes("default") ? "default" : efforts[0] ?? "default";
    const out = await cli.run(["config", "set"], {
      verify_inference: true,
      changes: { "inference.default.provider": provider, "inference.default.model": model, "inference.default.effort": effort },
    });
    if (out && out.kind === "result" && out.ok) onSaved();
  }

  const picker = (
    <>
      <ErrorNote title="Couldn’t load the list of models" message={options.error} />
      <Card>
        <SettingRow
          className="items-center"
          title="Model"
          description="Catalyst uses this model to work out what you’re asking for and to name tasks. It runs on your own Claude or ChatGPT plan."
          control={
            scanning && !options.doc ? (
              <Spinner />
            ) : (
              <PopUp
                label="Default model"
                value={value || UNCHOSEN}
                items={value ? items : [{ value: UNCHOSEN, label: items.length > 0 ? "Choose a model" : "No models yet. Sign in to an agent above to see its models.", disabled: true }, ...items]}
                disabled={cli.busy || items.length === 0}
                onChange={(v) => {
                  cli.setError(null);
                  setChoice(v);
                }}
              />
            )
          }
        />
        {missing.map((agent) =>
          signedOut.includes(agent) ? (
            <SignedOutAgentRow key={agent} provider={agent} onSignedIn={options.reload} />
          ) : (
            <SettingRow
              key={agent}
              className="items-center"
              icon={<ToolLogo provider={agent} />}
              title={toolName(agent)}
              description={unavailableText(agent, optionOf(agent)?.reason)}
            />
          ),
        )}
      </Card>
      {cli.busy && <p className="flex items-center justify-center gap-2 text-sm text-muted-foreground"><Spinner />Checking the model…</p>}
      <ErrorNote title="Couldn't use this model" message={cli.error} />
    </>
  );

  return { picker, canContinue: value !== "" && !cli.busy && !scanning, busy: cli.busy, save: () => void save(), rescan: options.reload, scanning };
}

/** Why a chosen agent offers no models when signing in would not fix it: "Codex isn't available — <reason>." */
function unavailableText(agent: string, reason: string | undefined): string {
  const name = toolName(agent);
  if (!reason) return `${name} isn't available, so it lists no models.`;
  return `${name} isn't available — ${/[.!?]$/.test(reason) ? reason : `${reason}.`}`;
}

/** "claude-opus-5-5" -> "Claude Opus 5.5", "gpt-5.5-codex" -> "GPT 5.5 Codex"; a date suffix is dropped. */
export function modelName(id: string): string {
  const words: string[] = [];
  for (const part of id.split("-")) {
    if (/^\d{8}$/.test(part)) continue;
    const last = words[words.length - 1];
    if (/^\d+$/.test(part) && last && /\d$/.test(last)) words[words.length - 1] = `${last}.${part}`;
    else words.push(/^gpt$/i.test(part) ? "GPT" : part.charAt(0).toUpperCase() + part.slice(1));
  }
  return words.join(" ");
}

/** "xhigh" -> "Extra high", "high" -> "High", "default" -> "Default". */
export const effortLabel = (effort: string) => (effort === "xhigh" ? "Extra high" : effort.charAt(0).toUpperCase() + effort.slice(1));

/** A model's pop-up value; providers never contain a colon. */
export const choiceOf = (provider: string, model: string) => `${provider}:${model}`;

/** A pop-up value split back into provider and model; null for one that names neither. */
export function splitChoice(value: string): [string, string] | null {
  const at = value.indexOf(":");
  return at > 0 ? [value.slice(0, at), value.slice(at + 1)] : null;
}

const itemLabel = (provider: string, model: string, available = true) => `${modelName(model)} · ${toolName(provider)}${available ? "" : " (signed out)"}`;

/**
 * Every model the signed-in agents offer, `first`'s own models first. A signed-out agent's models are
 * listed only while one of them is `chosen`, so nothing switches silently; a chosen model no longer
 * offered stays listed, but cannot be picked again.
 */
export function modelItems(options: readonly CheckerOption[], { first, chosen = "", recommend = false }: { first?: string; chosen?: string; recommend?: boolean }): PopUpItem[] {
  const ordered = first ? [...options.filter((o) => o.provider === first), ...options.filter((o) => o.provider !== first)] : options;
  const items: PopUpItem[] = ordered
    .filter((o) => o.available || chosen.startsWith(`${o.provider}:`))
    .flatMap((o) => o.models.map((m) => ({ value: choiceOf(o.provider, m.model), label: itemLabel(o.provider, m.model, o.available) })));
  // `recommend` labels the first available model, `first`'s own default, as the one to pick.
  const top = recommend ? items.find((i) => !i.disabled && !i.label.endsWith("(signed out)")) : undefined;
  if (top) top.label = `${top.label} (recommended)`;
  const split = splitChoice(chosen);
  if (split && !items.some((i) => i.value === chosen)) items.push({ value: chosen, label: itemLabel(split[0], split[1]), disabled: true });
  return items;
}
