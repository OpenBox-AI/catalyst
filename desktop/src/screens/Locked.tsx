import type { ConfigValue } from "../cli/types";

/** A path the managed settings file lives at, as opposed to a named owner such as an organization. */
const isPath = (s: string) => s.includes("/") || s.includes("\\");

/**
 * Who set a value outside the app, on the row it overrides; nothing when the app may change it.
 * A managed file's path and any other reason the CLI gives are the developer's own data.
 */
export function Locked({ value }: { value?: ConfigValue }) {
  if (!value?.read_only) return null;
  if (value.source === "env") {
    return <p className="mt-0.5 text-xs text-muted-foreground">Set by {value.reason?.includes("Claude Code settings") ? "Claude Code’s settings" : "your shell profile"}</p>;
  }
  const reason = value.reason ?? value.source;
  if (value.source === "managed") {
    return (
      <p className="mt-0.5 text-xs text-muted-foreground">
        {isPath(reason) ? "Locked by your organization" : <>Locked by <span data-user-content>{reason}</span></>}
      </p>
    );
  }
  return (
    <p className="mt-0.5 text-xs text-muted-foreground">
      Set by <span data-user-content>{reason}</span>
    </p>
  );
}
