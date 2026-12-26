import { useState, type ReactNode } from "react";
import { Icon } from "../../ui/icons";
import { Button } from "@/components/ui/button";
import { Prose } from "../timeline-prose";

type Props = { text: string; onFile: (path: string) => void };

// Link labels are untrusted. Show the actual destination in a separate preview
// action, and let the host recheck it against the selected project handle.
function references(text: string) {
  const paths = new Set<string>();
  for (const line of text.split("\n")) {
    if (line.includes("`")) continue;
    for (const match of line.matchAll(/(?<!!)\[[^\[\]]{1,256}\]\(([^()]{1,1024})\)/g)) {
      const path = match[1]!.replace(/^\.\//, "");
      if (path.split("/").every(part => /^[\p{L}\p{N}_-][\p{L}\p{M}\p{N}_ .-]*$/u.test(part) && !/[. ]$/.test(part))) paths.add(path);
      if (paths.size === 32) return paths;
    }
  }
  return paths;
}

function highlighted(code: string) {
  // Keep tokenization bounded during streaming. Preserve every byte for copy.
  if (code.length > 32_768) return code;
  const tokens = /(\/\/[^\n]*|#[^\n]*|"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|\b(?:async|await|break|case|class|const|continue|def|else|export|false|fn|for|from|func|function|if|import|in|let|match|new|null|pub|return|struct|true|type|use|var|while|\d+)\b)/g;
  return code.split(tokens).map((token, index) => index % 2 === 0 ? token :
    <span key={index} className={/^(?:\/\/|#)/.test(token) ? "text-muted-foreground italic" :
      /^['"]/.test(token) ? "text-primary" : "font-semibold text-foreground"}>{token}</span>);
}

function Code({ code, language }: { code: string; language: string }) {
  const [copy, setCopy] = useState<{ code: string; status: string }>();
  async function copyCode() {
    try {
      await navigator.clipboard.writeText(code);
      setCopy({ code, status: "Copied" });
    } catch {
      setCopy({ code, status: "Copy failed. Select the code to copy it." });
    }
  }
  return <div className="min-w-0 overflow-hidden rounded-lg border bg-muted/40">
    <div className="flex flex-wrap items-center gap-2 border-b px-3 py-1 text-xs text-muted-foreground">
      <span className="mr-auto font-mono">{language || "Code"}</span>
      <span role="status">{copy?.code === code && copy.status}</span>
      <Button type="button" variant="ghost" size="sm" disabled={!code} onClick={copyCode}><Icon name="copy" size={14} />Copy code</Button>
    </div>
    <pre tabIndex={0} aria-label={language ? language + " code" : "Code"} className="max-h-96 overflow-auto p-3 text-xs leading-relaxed"><code>{highlighted(code)}</code></pre>
  </div>;
}

export default function AgentResponse({ text, onFile }: Props) {
  const blocks: ReactNode[] = [];
  let start = 0;
  let fence = "";
  let language = "";
  function prose(end: number) {
    const part = text.slice(start, end);
    if (!part.trim()) return;
    // Long, malformed Markdown lines can cause quadratic work in the shared parser.
    if (part.length > 65_536 || part.split("\n").some(line => line.length > 4096)) {
      blocks.push(<p key={start} className="whitespace-pre-wrap">{part}</p>);
      return;
    }
    const paths = references(part);
    blocks.push(<div key={start} className="min-w-0 space-y-2">
      <Prose text={part} />
      {paths.size > 0 && <div className="flex flex-wrap gap-1">
        {[...paths].map(path => <Button key={path} type="button" variant="outline" size="sm"
          className="h-auto min-h-8 max-w-full whitespace-normal" aria-label={"Preview " + path} onClick={() => onFile(path)}>
          <Icon name="file" size={14} /><bdi className="min-w-0 wrap-anywhere">{path}</bdi>
        </Button>)}
      </div>}
    </div>);
  }
  for (const m of text.matchAll(/^ {0,3}(`{3,}|~{3,})([^\r\n]*)(?:\r?\n|$)/gm)) {
    const marker = m[1]!;
    const info = m[2]!.trim();
    if (!fence) {
      prose(m.index);
      fence = marker;
      language = /^[\w.+#-]{1,32}$/.test(info) ? info : "";
    } else {
      if (info || !marker.startsWith(fence)) continue;
      blocks.push(<Code key={start} code={text.slice(start, m.index)} language={language} />);
      fence = "";
    }
    start = m.index + m[0].length;
  }
  if (fence) blocks.push(<Code key={start} code={text.slice(start)} language={language} />);
  else prose(text.length);
  return <div data-user-content="" className="min-w-0 space-y-3 wrap-anywhere">{blocks}</div>;
}
