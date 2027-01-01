import { Button } from "./controls";
import { Note } from "./layout";
import { AppIcon } from "./logo";
import { Modal } from "./parts";

/** How a version reads in About. Releases carry their tag; a local build is `0.0.0-dev`, or
 *  `0.0.0-dev.internal.<number>+<commit>` from scripts/internal-build-version.py, and says so in words. */
export function versionLine(version: string | null): string {
  if (!version) return "Version unknown";
  const dev = /^0\.0\.0-dev(?:\.internal\.(\d+))?(?:\+([0-9a-f]+))?$/.exec(version);
  if (!dev) return `Version ${version}`;
  const [, number, commit] = dev;
  return ["Development build", number && `build ${number}`, commit && `commit ${commit}`].filter(Boolean).join(", ");
}

/** Catalyst → About Catalyst: the app icon, its name and version. The version lives here, not in Settings. */
export default function AboutWindow({ version, onClose }: { version: string | null; onClose: () => void }) {
  return (
    <Modal label="About Catalyst" onClose={onClose} actions={<Button variant="secondary" onClick={onClose}>Close</Button>}>
      <div className="flex flex-col items-center gap-2 text-center">
        <AppIcon size={64} />
        <h2 className="font-heading text-lg font-semibold text-foreground">Catalyst</h2>
        <Note>by OpenBox</Note>
        <Note>{versionLine(version)}</Note>
      </div>
    </Modal>
  );
}
