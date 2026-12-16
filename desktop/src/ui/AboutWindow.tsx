import { Button } from "./controls";
import { Note } from "./layout";
import { AppIcon } from "./logo";
import { Modal } from "./parts";

/** OpenBox → About OpenBox: the app icon, its name and version. The version lives here, not in Settings. */
export default function AboutWindow({ version, onClose }: { version: string | null; onClose: () => void }) {
  return (
    <Modal label="About OpenBox" actions={<Button variant="secondary" onClick={onClose}>Close</Button>}>
      <div className="flex flex-col items-center gap-2 text-center">
        <AppIcon size={64} />
        <h2 className="font-heading text-lg font-semibold text-foreground">OpenBox</h2>
        <Note>Version {version ?? "—"}</Note>
      </div>
    </Modal>
  );
}
