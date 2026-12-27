import { useLayoutEffect, useRef, useState, type PointerEvent, type ReactNode } from "react";
import { Icon } from "../../ui/icons";
import { Button } from "@/components/ui/button";
import { Separator } from "@/components/ui/separator";

const MIN_LIST = 264;
const MIN_CHAT = 320;

/** Keep the user's fraction of the whole window even when Checks temporarily limits the split. */
export default function ChatListPane({ collapsed, navigation, children, fraction = 0.22, onToggle, onResize }: {
  collapsed: boolean;
  fraction?: number;
  onToggle: () => void;
  onResize: (fraction: number) => void;
  navigation: ReactNode;
  children: ReactNode;
}) {
  const split = useRef<HTMLDivElement>(null);
  const drag = useRef<{ pointer: number; x: number; width: number; fraction?: number } | null>(null);
  // Keep drag frames local so moving the divider does not rerender the entire window.
  const [preview, setPreview] = useState<number>();
  const [{ viewport, available }, setSize] = useState(() => ({ viewport: window.innerWidth, available: window.innerWidth }));
  useLayoutEffect(() => {
    const element = split.current!;
    const measure = () => setSize({ viewport: window.innerWidth, available: element.clientWidth || window.innerWidth });
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    window.addEventListener("resize", measure);
    return () => {
      observer.disconnect();
      window.removeEventListener("resize", measure);
    };
  }, []);

  const toggleLabel = collapsed ? "Show chat list" : "Hide chat list";
  const max = Math.max(MIN_LIST, Math.min(viewport * 0.4, available - MIN_CHAT));
  const clamp = (px: number) => Math.max(MIN_LIST, Math.min(max, px));
  const width = clamp(viewport * (preview ?? fraction));
  const resize = (px: number) => onResize(clamp(px) / viewport);
  function endDrag(event: PointerEvent) {
    const start = drag.current;
    if (!start || start.pointer !== event.pointerId) return;
    drag.current = null;
    if (start.fraction !== undefined) onResize(start.fraction);
    setPreview(undefined);
  }

  return <div ref={split} className="flex min-w-0 flex-1">
    <div id="workspace-chat-list" hidden={collapsed} className="relative shrink-0 max-compact:hidden" style={{ width }}>
      {navigation}
      <Separator orientation="vertical" decorative={false} tabIndex={0} aria-label="Resize chat list" aria-controls="workspace-chat-list"
        aria-valuemin={MIN_LIST} aria-valuemax={Math.round(max)} aria-valuenow={Math.round(width)}
        aria-valuetext={`${Math.round(width / viewport * 100)}% of window`}
        className="absolute inset-y-0 right-0 z-10 translate-x-1/2 cursor-col-resize touch-none select-none bg-transparent data-[orientation=vertical]:w-3 after:absolute after:inset-y-0 after:left-1/2 after:w-px after:bg-border hover:after:bg-primary focus-visible:ring-2 focus-visible:ring-ring active:after:bg-primary"
        onPointerDown={event => {
          if (event.button !== 0 || drag.current) return;
          event.currentTarget.setPointerCapture(event.pointerId);
          drag.current = { pointer: event.pointerId, x: event.clientX, width };
        }}
        onPointerMove={event => {
          const start = drag.current;
          if (!start || start.pointer !== event.pointerId) return;
          start.fraction = clamp(start.width + event.clientX - start.x) / viewport;
          setPreview(start.fraction);
        }}
        onPointerUp={endDrag} onPointerCancel={endDrag} onLostPointerCapture={endDrag}
        onKeyDown={event => {
          switch (event.key) {
            case "ArrowLeft": resize(width - viewport / 100); break;
            case "ArrowRight": resize(width + viewport / 100); break;
            case "Home": resize(MIN_LIST); break;
            case "End": resize(max); break;
            default: return;
          }
          event.preventDefault();
        }}
      />
    </div>
    <Button variant="outline" size="icon" aria-label={toggleLabel} title={toggleLabel}
      aria-expanded={!collapsed} aria-controls="workspace-chat-list" onClick={onToggle}
      className={`relative z-20 w-6 self-center rounded-full bg-card text-muted-foreground shadow-sm dark:bg-card max-compact:hidden ${collapsed ? "ml-1" : "-mx-3"}`}>
      <Icon name={collapsed ? "next" : "prev"} />
    </Button>
    <div className="flex min-w-0 flex-1 flex-col">{children}</div>
  </div>;
}
