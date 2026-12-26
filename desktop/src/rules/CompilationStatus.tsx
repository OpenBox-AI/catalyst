import { Button } from "../ui/controls";
import { Disclosure } from "../ui/disclosure";
import { CardBody, Note, Stack } from "../ui/layout";
import { Card, ErrorNote, Spinner, humanize } from "../ui/parts";
import { compilationFiles, type CompilationController } from "./compilation";

/** The compilation's raw timing, in the design system's code block. */
const CODE = "max-h-85 overflow-auto rounded-md border bg-secondary p-3 font-mono text-xs whitespace-pre-wrap wrap-anywhere text-foreground";

function total(values: number[]): number {
  return values.reduce((sum, value) => sum + value, 0);
}

/** A running or finished rule compilation: progress while it runs, what it kept when it ends. */
export function CompilationStatus({ operation }: { operation: CompilationController }) {
  if (!operation.repo) return null;

  const event = operation.events.findLast(e => e.event === "compilation");
  const progress = event?.progress as Record<string, unknown> | undefined;
  const streamed = new Map<string, ReturnType<typeof compilationFiles>[number]>();
  for (const entry of operation.events) {
    if (entry.event !== "compilation_file") continue;
    const [file] = compilationFiles({ kind: "result", ok: true, body: { schema_version: 1, event: "result", ok: true, kind: "rule_compilation", files: [entry.file] } });
    if (file) streamed.set(file.file, file);
  }
  const files = operation.running ? [...streamed.values()] : compilationFiles(operation.outcome);
  const completed = total(files.map(file => file.compiled.length));
  const remaining = total(files.map(file => file.remaining_unchecked));
  const cancelled = operation.outcome?.kind === "result" && operation.outcome.body.cancelled;
  const currentRule = typeof event?.id === "string" && event.id ? ` · ${event.id}` : "";
  const model = typeof event?.model === "string" ? event.model : "";
  const cancelButton = operation.running && (
    <Button
      variant="secondary"
      size="sm"
      disabled={!operation.canCancel || operation.cancelling}
      onClick={operation.cancel}
    >
      {operation.cancelling ? "Stopping…" : "Stop checking rules"}
    </Button>
  );

  return (
    <Card title={operation.reference ? operation.running ? "Rechecking rule" : operation.error ? "Some rules weren’t checked" : "Preview ready" : "Restoring rules"} right={cancelButton}>
      <CardBody>
        <Stack gap="sm">
          <p className="font-mono text-xs text-muted-foreground wrap-anywhere">{operation.repo}</p>
          <div role="status" aria-live="polite" className="flex flex-col gap-1 text-sm text-foreground">
            {operation.running && (
              <p className="flex items-center gap-2">
                <Spinner />
                <span>
                  {operation.cancelling ? "Stopping…" : humanize(String(progress?.state ?? "waiting"))}
                  {currentRule}
                </span>
              </p>
            )}
            {operation.running && files.length > 0 && <p>{completed} saved so far · {files.some(f => f.remaining_unknown) ? "count unavailable" : `${remaining} ${remaining === 1 ? "rule" : "rules"} still to check`}</p>}
            {!operation.running && files.length > 0 && (
              <p>{completed} checked · {files.some(f => f.remaining_unknown) ? "count unavailable" : `${remaining} ${remaining === 1 ? "rule" : "rules"} still to check`}{cancelled ? " · Cancelled" : ""}</p>
            )}
          </div>
          {model && <Note>Model: {model}</Note>}
          <ErrorNote message={operation.error} />
          {files.map(file => (
            <div key={file.file} className="flex flex-col gap-1 text-sm text-foreground">
              {file.note && <p>{file.note}</p>}
              {[...(file.failed ?? []), ...(file.conflicts ?? [])].map((message, index) => (
                <p key={index} className="wrap-anywhere">{message}</p>
              ))}
              {!!file.cancelled?.length && <p>{file.cancelled.length} cancelled. Completed checks were kept.</p>}
            </div>
          ))}
          {progress && (
            <Disclosure summary="Timing details">
              <pre className={CODE}>{JSON.stringify(progress, null, 2)}</pre>
            </Disclosure>
          )}
        </Stack>
      </CardBody>
    </Card>
  );
}
