// The web page's entry (web.html, `npm run web`): the desktop app's own Shell, every screen as the app
// has it, over the data `?data=` names: live (default, this Mac's real CLI through the web bridge),
// sim (the simulated CLI, in memory), fixtures (the visual-acceptance set) or snapshot (a capture of
// this Mac's real output). The offline file (`npm run web:build`) is always sim: it has no server.
import { StrictMode, useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import { AppProvider, useApp } from "../app-context";
import type { OnboardingStep } from "../onboarding-progress";
import Shell from "../Shell";
import { stopRunningTour } from "../ui/tour";
import { initializeTheme } from "../theme";
import "../styles/index.css";
import "./web-page.css";
import { dataModeOf, type DataMode, type WebMode } from "./mode";
import WebNote from "./web-note";

const OFFLINE = import.meta.env.MODE === "offline";
const query = new URLSearchParams(window.location.search);
const data: DataMode = OFFLINE ? "sim" : dataModeOf(query);

async function load(): Promise<WebMode> {
  if (OFFLINE) return (await import("./sim/mode")).simMode(query);
  switch (data) {
    case "sim": return (await import("./sim/mode")).simMode(query);
    case "fixtures": return (await import("./fixtures")).fixturesMode();
    case "snapshot": return (await import("./snapshot")).snapshotMode(query);
    case "live": return (await import("./live/mode")).liveMode(query);
  }
}

/** What App.tsx's window does around the Shell, without the native quit event a browser never sends. */
function Window({ setupStep }: { setupStep?: OnboardingStep }) {
  const { platform } = useApp();
  useEffect(() => platform.track("app_opened"), [platform]);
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
  return <Shell setupStep={setupStep} />;
}

/**
 * The page: the app over the mode's services, and the corner note. Start Over (simulated data only)
 * stops any tour, puts the simulated Mac and the page's storage back to a Mac that has never run
 * OpenBox, and starts the app's session again, at Welcome: no reload, no URL to edit.
 */
function Page({ mode }: { mode: WebMode }) {
  const [run, setRun] = useState<{ generation: number; setupStep?: OnboardingStep }>({ generation: 0, setupStep: mode.setupStep });
  const startOver = mode.startOver;
  return (
    <>
      <AppProvider key={run.generation} runCli={mode.runCli} platform={mode.platform}>
        <Window setupStep={run.setupStep} />
      </AppProvider>
      <WebNote
        label={mode.label}
        live={data === "live"}
        onStartOver={startOver && (() => {
          stopRunningTour();
          startOver();
          setRun((current) => ({ generation: current.generation + 1, setupStep: "welcome" }));
        })}
      />
    </>
  );
}

const mode = await load();
initializeTheme();
const root = document.getElementById("root");
if (!root) throw new Error("web.html has no #root element");
createRoot(root).render(
  <StrictMode>
    <Page mode={mode} />
  </StrictMode>,
);
mode.afterRender?.();
