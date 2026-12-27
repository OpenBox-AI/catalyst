import type { ComponentPropsWithRef, ReactNode } from "react";
import { cn } from "cn";

/**
 * Settings' layout: a section is a heading (with an optional control or note at its right) over rows
 * that each rule a line above themselves. No card around them, so a tab reads as one column of
 * headed lists. Resources, Storage and Vault, shown as Settings tabs, use the same parts.
 */
export function SettingsSection({ title, right, label, className, children, ...rest }: Omit<ComponentPropsWithRef<"section">, "title"> & { title: ReactNode; right?: ReactNode; /** The region's name, when the title is not plain text. */ label?: string }) {
  return (
    <section aria-label={label ?? (typeof title === "string" ? title : undefined)} data-slot="settings-section" className={cn("flex min-w-0 flex-col", className)} {...rest}>
      <div className="flex items-center justify-between gap-3 pb-1.5">
        <h2 className="text-base font-semibold text-foreground">{title}</h2>
        {right && <div className="flex flex-none items-center gap-2 text-sm text-muted-foreground">{right}</div>}
      </div>
      <div className="flex flex-col">{children}</div>
    </section>
  );
}

/** One row of a section: a title and its sentence on the left, the control on the right. Extra lines
 *  (children) go under the sentence. */
export function SettingsItem({ title, description, control, className, children, ...rest }: Omit<ComponentPropsWithRef<"div">, "title"> & { title: ReactNode; description?: ReactNode; control?: ReactNode }) {
  return (
    <div data-slot="settings-item" className={cn("flex items-center gap-4 border-t py-3", className)} {...rest}>
      <div className="min-w-0 flex-1">
        <div className="font-semibold wrap-break-word text-foreground">{title}</div>
        {description && <div className="text-sm wrap-anywhere text-muted-foreground">{description}</div>}
        {children}
      </div>
      {control && <div className="flex flex-none flex-wrap items-center justify-end gap-2">{control}</div>}
    </div>
  );
}

/** A ruled block in a section for anything that is not a title-and-control row: a sentence, a list. */
export function SettingsBlock({ className, ...rest }: ComponentPropsWithRef<"div">) {
  return <div data-slot="settings-block" className={cn("border-t py-3 text-sm text-muted-foreground", className)} {...rest} />;
}
