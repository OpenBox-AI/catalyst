import type { ReactNode } from "react";
import { useApp } from "../app-context";
import { Callout } from "./callout";
import { Button } from "./controls";
import { Badge } from "./parts";

/**
 * Catalyst's plans. What one developer runs on their own machine is free: the Vault, resource
 * management, storage cleanup and personal Multiplayer. What a team shares through the platform is
 * the paid team plan: team presence and the shared Team Vault. The platform enforces it (the
 * catalyst_team feature); these say it where it applies.
 */
export type CatalystPlan = "free" | "team";

/** "Free" on a feature every plan includes, "Team Plan" on one only the paid plan does. */
export function PlanBadge({ plan }: { plan: CatalystPlan }) {
  return plan === "free" ? <Badge tone="gray">Free</Badge> : <Badge tone="brand">Team Plan</Badge>;
}

/**
 * A team feature the organization's plan does not include: what it is, and the next step. The CLI
 * names where to upgrade (`upgrade_url`) only for an organization on the hosted platform; a
 * self-hosted organization has no page this app can open, so it is told to ask its administrator.
 */
export function NeedsTeamPlan({ feature, upgradeUrl, children }: { feature: string; upgradeUrl?: string; children?: ReactNode }) {
  const { platform } = useApp();
  const link = upgradeUrl?.startsWith("https://") ? upgradeUrl : undefined;
  return (
    <Callout
      tone="brand"
      label={`${feature} needs the Team plan`}
      title={`${feature} is part of the Team plan`}
      action={link && <Button size="sm" variant="secondary" onClick={() => void platform.openUrl(link).catch(() => undefined)}>See Plans</Button>}
    >
      {children ?? "Your organization's plan doesn't include it."}{" "}
      {link ? "An administrator can upgrade the organization's plan." : "Ask your OpenBox administrator to enable the Team plan."}
    </Callout>
  );
}
