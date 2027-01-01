import { useMemo, useState } from "react";
import { useApp } from "../app-context";
import { Button, PopUp, SearchField, SegmentedControl } from "../ui/controls";
import { FEATURE_AREAS, readPins, searchFeatures, writePins, type Feature } from "../ui/features";
import { Note } from "../ui/layout";
import { Badge, Modal } from "../ui/parts";
import type { Section } from "../ui/sections";

const ALL = "all";
/** Help › Explore features: every capability under its handbook ID, searchable by today's name, a
 *  former one or a technical one, filtered by area or pins, each with what it is for, what it can't
 *  do and one way to it. A guide is labelled as a guide; Browser Chats is outside this release. */
export default function FeaturesDirectory({ onOpen, onClose }: { onOpen: (section: Section) => void; onClose: () => void }) {
  const { platform } = useApp();
  const [query, setQuery] = useState("");
  const [area, setArea] = useState<string>(ALL);
  const [show, setShow] = useState<"all" | "pinned">("all");
  const [pins, setPins] = useState<string[]>(readPins);

  const shown = useMemo(() => searchFeatures(query).filter((f) => (area === ALL || f.area === area) && (show === "all" || pins.includes(f.id))), [query, area, show, pins]);
  const filtered = query.trim() !== "" || area !== ALL || show !== "all";

  const togglePin = (id: string) => {
    const next = pins.includes(id) ? pins.filter((p) => p !== id) : [...pins, id];
    setPins(next);
    writePins(next);
  };
  const reachable = (f: Feature) => f.open !== undefined && !f.kind && !platform.upcoming?.has(f.open);

  return (
    <Modal label="Explore features" title="Explore features" wide scrollBody onClose={onClose} actions={<Button variant="secondary" onClick={onClose}>Close</Button>}>
      <div className="flex flex-wrap items-center gap-2">
        <SearchField label="Search features" value={query} onChange={setQuery} className="min-w-48 flex-1" />
        <PopUp label="Area" value={area} onChange={setArea} items={[{ value: ALL, label: "All areas" }, ...FEATURE_AREAS.map((a) => ({ value: a, label: a }))]} />
        <SegmentedControl label="Show" value={show} onChange={setShow} options={[{ value: "all", label: "All" }, { value: "pinned", label: "Pinned" }]} />
      </div>
      <div className="flex items-center gap-3 text-sm text-muted-foreground" role="status">
        <span>{shown.length} {shown.length === 1 ? "feature" : "features"}</span>
        {filtered && <Button variant="link" size="sm" onClick={() => { setQuery(""); setArea(ALL); setShow("all"); }}>Clear filters</Button>}
      </div>
      {shown.length === 0 ? (
        <Note>{show === "pinned" && pins.length === 0 ? "Nothing pinned yet. Pin a feature to keep it here." : "No features match. Try a plain task, such as “stop an agent editing a file”, or a former name."}</Note>
      ) : (
        <ul aria-label="Features" className="flex flex-col divide-y divide-border">
          {shown.map((f) => (
            <li key={f.id} aria-label={f.name} className="flex flex-col gap-1 py-3">
              <div className="flex flex-wrap items-center gap-2">
                <span className="font-medium text-foreground">{f.name}</span>
                <span className="font-mono text-xs text-muted-foreground">{f.id}</span>
                {f.kind === "guide" && <Badge>Guide</Badge>}
                {f.kind === "outside" && <Badge tone="warn">Not in this version</Badge>}
                {f.kind === "setup" && <Badge>Part of setup</Badge>}
                <span className="ml-auto flex items-center gap-2">
                  {reachable(f) && <Button size="sm" variant="secondary" onClick={() => { onOpen(f.open!); onClose(); }}>Open</Button>}
                  {f.kind !== "outside" && (
                    <Button size="sm" variant="tertiary" aria-pressed={pins.includes(f.id)} aria-label={`${pins.includes(f.id) ? "Unpin" : "Pin"} ${f.name}`} onClick={() => togglePin(f.id)}>
                      {pins.includes(f.id) ? "Pinned" : "Pin"}
                    </Button>
                  )}
                </span>
              </div>
              {/* Former names find a feature but are never shown: the app no longer says them. */}
              <span className="text-xs text-muted-foreground">{f.area}</span>
              <p className="text-sm text-foreground">{f.benefit}</p>
              {f.limits && <p className="text-sm text-muted-foreground">Limits: {f.limits}</p>}
            </li>
          ))}
        </ul>
      )}
    </Modal>
  );
}
