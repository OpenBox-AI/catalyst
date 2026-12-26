import { useEffect, useState } from "react";
import { useApp } from "../app-context";
import { isBetaBuild } from "../beta";
import { Button } from "../ui/controls";
import { Note } from "../ui/layout";
import Welcome, { BETA_WELCOME_LEDE, BetaWelcome, SetupPage } from "./Welcome";

type Screen = "beta" | "welcome";

/**
 * Show Onboarding (Help, or the sidebar's ?): the onboarding's opening screens again, the private
 * beta's welcome (in a beta build) and Welcome, then the walkthrough over Overview. Setup's own steps
 * (agents, organization, settings) and its install are left out: on a set-up Mac they would reinstall,
 * and Settings already holds every choice they make. Close, or Escape, ends it with nothing changed.
 */
export default function OnboardingReplay({ onTour, onClose }: { onTour: () => void; onClose: () => void }) {
  const { platform } = useApp();
  const beta = isBetaBuild();
  const [screen, setScreen] = useState<Screen>(beta ? "beta" : "welcome");
  const [feedback, setFeedback] = useState(false);
  useEffect(() => {
    if (!beta) return;
    let live = true;
    platform.feedbackEnabled().then((on) => { if (live) setFeedback(on); }, () => undefined);
    return () => { live = false; };
  }, [platform, beta]);
  useEffect(() => {
    const escape = (event: KeyboardEvent) => { if (event.key === "Escape") onClose(); };
    window.addEventListener("keydown", escape);
    return () => window.removeEventListener("keydown", escape);
  }, [onClose]);

  // The footer's left button closes the replay on its first page and goes back on the second;
  // Escape closes it from either.
  return <div data-capture-root className="flex h-full bg-background">
    {screen === "beta"
      ? <SetupPage hero title="Welcome to the private beta" lede={BETA_WELCOME_LEDE} onBack={onClose} backLabel="Close" actions={<Button variant="primary" onClick={() => setScreen("welcome")}>Next</Button>}>
        <BetaWelcome feedback={feedback} />
      </SetupPage>
      : <SetupPage title="Welcome to Catalyst" onBack={beta ? () => setScreen("beta") : onClose} backLabel={beta ? "Back" : "Close"}
        actions={<Button variant="primary" className="openbox-pulse" onClick={onTour}>Show me around</Button>}>
        <Welcome /><Note className="text-center">Your setup stays as it is. This walks you through the app.</Note>
      </SetupPage>}
  </div>;
}
