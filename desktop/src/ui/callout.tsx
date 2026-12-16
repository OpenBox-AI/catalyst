import type { ReactNode } from "react";
import { cn } from "cn";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Icon, type IconName } from "./icons";

export type CalloutTone = "neutral" | "brand" | "warn" | "err";

/** Tint and edge per tone. Body text is the design system's secondary text on every tint: it holds
 *  4.5:1 on all four in both themes, where the error text token does not on the light error tint. */
const TONE: Record<CalloutTone, string> = {
  neutral: "bg-secondary",
  brand: "border-badge-brand-border bg-tint-brand",
  warn: "border-badge-warning-border bg-tint-warning",
  err: "border-badge-error-border bg-tint-error [&>svg]:text-tint-error-icon",
};

/** Preflight strips list markers and code styling; a callout body brings them back. */
const BODY = "text-secondary-foreground [&_ol]:list-decimal [&_ol]:pl-5 [&_ul]:list-disc [&_ul]:pl-5 [&_code]:rounded-xs [&_code]:bg-background [&_code]:px-1 [&_code]:font-mono [&_code]:text-xs";

/**
 * A tinted panel for context, warnings and next steps: optional icon, bold title, body and one
 * action on the right. With a label it is a named region, so assistive tech can jump to it. It is
 * never an alert: nothing about it is urgent enough to interrupt a screen reader. It has no outer
 * margin; the parent spaces it.
 */
export function Callout({ tone = "neutral", icon, title, action, label, className, children }: { tone?: CalloutTone; icon?: IconName; title?: ReactNode; action?: ReactNode; label?: string; className?: string; children?: ReactNode }) {
  return (
    <Alert
      role={label ? "region" : undefined}
      aria-label={label}
      className={cn("rounded-xl p-4 text-secondary-foreground", TONE[tone], className)}
    >
      {icon && <Icon name={icon} size={18} />}
      <div className="col-start-2 flex items-start gap-3">
        <div className="min-w-0 flex-1">
          {title && <AlertTitle className="line-clamp-none font-semibold text-foreground">{title}</AlertTitle>}
          {children && <AlertDescription className={BODY}>{children}</AlertDescription>}
        </div>
        {action}
      </div>
    </Alert>
  );
}
