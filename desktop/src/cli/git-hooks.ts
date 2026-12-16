import type { Versioned } from "./types";

export type GitHookState = "ready" | "missing" | "repair" | "conflict" | "unavailable";

export interface GitHook {
  name: string;
  state: GitHookState;
  detail: string;
}

export interface GitHooks extends Versioned {
  repository: string;
  hooks_dir: string;
  ready: boolean;
  can_install: boolean;
  hooks: GitHook[];
  attribution?: {
    provider: string;
    mode: "standalone" | "cloud";
    state: "local_ready" | "cloud_ready" | "unavailable";
    detail: string;
  };
}

const hookNames = ["prepare-commit-msg", "post-commit"] as const;
const hookStates: GitHookState[] = ["ready", "missing", "repair", "conflict", "unavailable"];
const installableStates: GitHookState[] = ["ready", "missing", "repair"];

function isHook(value: unknown): value is GitHook {
  if (!value || typeof value !== "object") return false;
  const hook = value as GitHook;
  return hookStates.includes(hook.state) && typeof hook.detail === "string";
}

export function isGitHooks(value: unknown): value is GitHooks {
  if (!value || typeof value !== "object") return false;
  const hooks = value as GitHooks;
  if (hooks.schema_version !== 1 || typeof hooks.repository !== "string" || hooks.repository.length === 0) return false;
  if (typeof hooks.hooks_dir !== "string" || hooks.hooks_dir.length === 0) return false;
  if (typeof hooks.ready !== "boolean" || typeof hooks.can_install !== "boolean") return false;
  if (!Array.isArray(hooks.hooks) || hooks.hooks.length !== hookNames.length || !hooks.hooks.every(isHook)) return false;
  if (!hookNames.every((name) => hooks.hooks.filter((hook) => hook.name === name).length === 1)) return false;
  if (hooks.attribution !== undefined) {
    const a = hooks.attribution;
    if (!a || !["codex", "claude-code", "muse"].includes(a.provider) || typeof a.detail !== "string") return false;
    if (!["standalone", "cloud"].includes(a.mode)) return false;
    if (a.state !== "unavailable" && a.state !== (a.mode === "standalone" ? "local_ready" : "cloud_ready")) return false;
  }

  const ready = hooks.hooks.every((hook) => hook.state === "ready");
  const canInstall = !ready && hooks.hooks.every((hook) => installableStates.includes(hook.state));
  return hooks.ready === ready && hooks.can_install === canInstall;
}
