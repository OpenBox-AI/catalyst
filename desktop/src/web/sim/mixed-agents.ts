import type { SetupPrerequisites } from "../../platform/types";
/** `?agents=mixed`: the three states setup's agent list must read well in, side by side: a verified
 *  install of the developer's that is signed in, one that cannot be used, and one that is signed out. */
export function mixedAgents(tools: SetupPrerequisites["tools"]): SetupPrerequisites["tools"] {
  if (new URLSearchParams(window.location.search).get("agents") !== "mixed") return tools;
  return tools.map((tool) => tool.provider === "claude-code"
    ? { ...tool, installed: true, selected: true, governed: false, sign_in: "signed_in", runtime_source: "external-verified", runtime_version: "2.1.353",
      detected: { path: "/Users/you/.local/bin/claude", version: "2.1.353", verified: true } }
    : tool.provider === "codex"
      ? { ...tool, installed: false, selected: false, governed: false, sign_in: undefined, runtime_source: "bundled",
        detected: { path: "/Users/you/.nvm/versions/node/v22.14.0/bin/codex", reason: "it is a launcher script or is not built for this computer" } }
      : { ...tool, installed: true, selected: false, governed: false, sign_in: "signed_out", runtime_source: "external-verified", runtime_version: "1.5.0",
        detected: { path: "/Applications/Muse Code.app", version: "1.5.0", verified: true } });
}
