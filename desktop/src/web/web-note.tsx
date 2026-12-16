import { useEffect, useState } from "react";
import { Button } from "../ui/controls";
import { Badge } from "../ui/parts";
import { onStandIn, type StandIn } from "./platform";

/** How long a stand-in's notice stays up. */
const STAND_IN_MS = 4000;

/**
 * The web page's one addition to the window: a quiet note naming where the data comes from (the live CLI
 * binary, or which simulated set), and, for a moment, a desktop-only action the browser answered in
 * place. It sits in a strip of its own under the window (web-page.css stops the window above it), so it
 * never covers the page, and under the dialog and sheet layer (shadcn's overlays and their content are
 * z-50). On simulated data it also offers Start Over (`onStartOver`).
 */
export default function WebNote({ label, live, onStartOver }: { label: string; live: boolean; onStartOver?: () => void }) {
  const [standIn, setStandIn] = useState<StandIn | null>(null);
  useEffect(() => {
    let timer: number | undefined;
    const off = onStandIn((s) => {
      setStandIn(s);
      window.clearTimeout(timer);
      timer = window.setTimeout(() => setStandIn(null), STAND_IN_MS);
    });
    return () => {
      off();
      window.clearTimeout(timer);
    };
  }, []);
  return (
    <div className="fixed inset-x-0 bottom-0 z-40 flex h-(--web-note-height) items-center justify-end gap-2 border-t bg-page px-3" data-web-note>
      <div aria-live="polite" className="min-w-0 truncate">{standIn && <Badge tone="warn">{`${standIn.action} · ${standIn.detail}`}</Badge>}</div>
      {onStartOver && (
        <Button size="sm" variant="secondary" onClick={onStartOver}>
          Start Over
        </Button>
      )}
      <div role="note" title={label}>
        <Badge tone={live ? "brand" : "gray"} dot={live}>{label}</Badge>
      </div>
    </div>
  );
}
