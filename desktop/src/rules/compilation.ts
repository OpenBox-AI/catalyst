import { useEffect, useRef, useState } from "react";
import { messageOf, type CliOutcome, type CliRun } from "../cli/bridge";
import type { RunCli } from "../app-context";
import type { EventLine } from "../cli/types";

export interface RuleReference {
  id: string;
  personal: boolean;
}

export interface CompilationFile {
  file: string;
  compiled: string[];
  failed?: string[];
  conflicts?: string[];
  cancelled?: string[];
  skipped?: string[];
  note?: string;
  remaining_unchecked: number;
  remaining_unknown?: boolean;
}

export interface CompilationState {
  repo: string;
  reference?: RuleReference;
  running: boolean;
  cancelling: boolean;
  revision: number;
  events: EventLine[];
  outcome: CliOutcome | null;
  error: string | null;
}

const EMPTY: CompilationState = {
  repo: "",
  running: false,
  cancelling: false,
  revision: 0,
  events: [],
  outcome: null,
  error: null,
};

function compilationArgs(repo: string, reference?: RuleReference): string[] {
  return ["rules", "compile", reference ? "--progress" : "--all", "--repo", repo];
}

function compilationError(outcome: CliOutcome, reference?: RuleReference): string | null {
  if (outcome.kind === "error") {
    if (/unknown command|unknown flag|flag provided but not defined|usage:/i.test(outcome.message)) return "Update Catalyst to restore rules.";
    return outcome.message || "Catalyst couldn’t check your rules. Make sure your default model is signed in (Settings › General).";
  }
  const isBatchResult = outcome.kind === "result" && outcome.body.kind === "rule_compilation";
  return !reference && !isBatchResult ? "Update Catalyst to restore rules." : null;
}

/** Owned by AppSession so navigating away never starts a duplicate or loses results. */
export function useCompilationController(runCli: RunCli) {
  const [state, setState] = useState<CompilationState>(EMPTY);
  const active = useRef<CliRun | null>(null);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      active.current?.cancel?.();
    };
  }, []);

  const update = (change: (current: CompilationState) => CompilationState) => {
    if (mounted.current) setState(change);
  };

  async function start(repo: string, reference?: RuleReference, feedback?: Record<string, unknown>): Promise<CliOutcome | null> {
    if (active.current) return null;
    const input = reference ? { rule: reference, ...feedback } : undefined;
    const run = runCli(compilationArgs(repo, reference), input);
    active.current = run;
    update(current => ({ ...EMPTY, revision: current.revision, repo, reference, running: true }));
    try {
      for await (const event of run.events) {
        if (event.event === "document") continue;
        update(current => ({ ...current, events: [...current.events.slice(-199), event as EventLine] }));
      }
      const outcome = await run.done;
      update(current => ({ ...current, outcome, error: compilationError(outcome, reference) }));
      return outcome;
    } catch (error) {
      update(current => ({ ...current, error: messageOf(error) }));
      return null;
    } finally {
      active.current = null;
      update(current => ({ ...current, running: false, cancelling: false, revision: current.revision + 1 }));
    }
  }

  function cancel() {
    if (!active.current?.cancel) return;
    update(current => ({ ...current, cancelling: true }));
    active.current.cancel();
  }

  return { ...state, start, cancel, canCancel: !!active.current?.cancel };
}
export type CompilationController = ReturnType<typeof useCompilationController>;

export function compilationFiles(outcome: CliOutcome | null): CompilationFile[] {
  if (outcome?.kind !== "result" || outcome.body.kind !== "rule_compilation" || !Array.isArray(outcome.body.files)) {
    return [];
  }
  return outcome.body.files.filter((file): file is CompilationFile => (
    typeof file === "object"
    && file !== null
    && typeof file.file === "string"
    && Array.isArray(file.compiled)
    && typeof file.remaining_unchecked === "number"
  ));
}

export interface CompilationModelDoc {
  schema_version: number;
  compilation: { provider?: string; model?: string; effort?: string; reason?: string };
}

export function isCompilationModel(v: unknown): v is CompilationModelDoc {
  if (typeof v !== "object" || v === null) return false;
  const document = v as CompilationModelDoc;
  return typeof document.schema_version === "number"
    && typeof document.compilation === "object"
    && document.compilation !== null;
}
