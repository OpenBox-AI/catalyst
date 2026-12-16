import { listen } from "@tauri-apps/api/event";
import { useEffect, useState } from "react";
import { AppProvider } from "./app-context";
import { runCli } from "./cli/bridge";
import { startupUpgrade, tauriPlatform } from "./platform/tauri";
import Shell from "./Shell";
import StartupUpgrade from "./ui/StartupUpgrade";

/** Sent by the Rust side while quitting waits for a running setup step. */
const QUITTING_EVENT = "openbox://quitting";

export default function App() {
  const [quitting, setQuitting] = useState<string | null>(null);

  // A file dropped anywhere but Send Feedback must not replace the app with that file.
  useEffect(() => {
    const ignore = (e: DragEvent) => e.preventDefault();
    window.addEventListener("dragover", ignore);
    window.addEventListener("drop", ignore);
    return () => {
      window.removeEventListener("dragover", ignore);
      window.removeEventListener("drop", ignore);
    };
  }, []);

  useEffect(() => {
    const off = listen<string>(QUITTING_EVENT, (e) => setQuitting(e.payload));
    return () => void off.then((f) => f());
  }, []);

  // Shell also draws the Software Update window, which the app menu opens.
  return (
    <StartupUpgrade bridge={startupUpgrade}>
      <AppProvider runCli={runCli} platform={tauriPlatform}>
        <Shell quitting={quitting} />
      </AppProvider>
    </StartupUpgrade>
  );
}
