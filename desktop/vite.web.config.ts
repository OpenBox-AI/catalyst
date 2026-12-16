// The web page that pairs with the desktop app (`npm run web`, `npm run web:build`): the same React
// source on 127.0.0.1:1430, with the live web bridge (src/web/live/server.ts) standing in for the
// Rust side. `--mode offline` builds the simulated page that scripts/build-web.mjs inlines into one file.
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { fileURLToPath } from "node:url";
import { defineConfig, type Plugin } from "vite";
import { bridgeHostRefusal, createLiveBridge, frameDenial } from "./src/web/live/server";
import { shutdownOnSignals, type SignalTarget } from "./src/web/live/shutdown";

const PORT = 1430;
const here = fileURLToPath(new URL(".", import.meta.url));

type LiveBridge = Pick<ReturnType<typeof createLiveBridge>, "middleware" | "close">;
interface Closable { close(): Promise<unknown> }
/** The bridges and servers open in this process, and its one set of stop-signal handlers. */
interface WebProcess { bridges: Set<LiveBridge>; servers: Set<Closable> }

/**
 * One record per process. A restart builds the new server (and a new copy of this plugin, since the
 * config module is loaded again) before it closes the old one, which may still be waiting for a running
 * change; both copies share this record on `globalThis`, keyed by the signal target (tests pass their own).
 */
function webProcess(proc: SignalTarget): WebProcess {
  const key = Symbol.for("openbox.web.process");
  const store = globalThis as { [key]?: WeakMap<SignalTarget, WebProcess> };
  const all = (store[key] ??= new WeakMap());
  let record = all.get(proc);
  if (!record) {
    const created: WebProcess = { bridges: new Set(), servers: new Set() };
    all.set(proc, (record = created));
    // Installed once and kept for the process's life, so a repeated Ctrl-C always finds them: a stop waits
    // for every open bridge, the one a restart is still closing included, then closes every server.
    // Vite closes plugins on SIGTERM but not on Ctrl-C or SIGHUP: all three come here.
    shutdownOnSignals(
      () => Promise.all([...created.bridges].map((b) => b.close())),
      () => Promise.all([...created.servers].map((s) => s.close().catch(() => undefined))),
      proc,
    );
  }
  return record;
}

/**
 * Mounts the bridge (and its loopback, Host and Origin guard) before everything else the dev server
 * serves, only on a loopback server; stopping or restarting the server waits for a running change as
 * quitting the app does. Every response forbids framing, the bridge's or not.
 */
export function liveBridge({ proc = process as SignalTarget, createBridge = (port: number): LiveBridge => createLiveBridge({ port }) }: { proc?: SignalTarget; createBridge?: (port: number) => LiveBridge } = {}): Plugin {
  let bridge: LiveBridge | undefined;
  let mountedOn: Closable | undefined;
  return {
    name: "openbox-live-bridge",
    configureServer(server) {
      const refusal = bridgeHostRefusal(server.config.server.host);
      if (refusal) {
        server.config.logger.warn(`[openbox web] ${refusal}`);
        server.middlewares.use(frameDenial);
      } else {
        const mounted = createBridge(PORT);
        bridge = mounted;
        mountedOn = server;
        server.middlewares.use(mounted.middleware);
        const open = webProcess(proc);
        open.bridges.add(mounted);
        open.servers.add(server);
      }
      // The page lives at web.html; the bare address opens it.
      server.middlewares.use((req, _res, next) => {
        if (req.url === "/" || req.url?.startsWith("/?")) req.url = `/web.html${req.url.slice(1)}`;
        next();
      });
    },
    async closeBundle() {
      // A restart waits here for a running change. The bridge stays in the process record until its
      // close finishes, so a stop signal meanwhile waits for it too.
      if (!bridge) return;
      await bridge.close();
      const open = webProcess(proc);
      open.bridges.delete(bridge);
      if (mountedOn) open.servers.delete(mountedOn);
      bridge = undefined;
      mountedOn = undefined;
    },
  };
}

export default defineConfig({
  root: here,
  // No HTML fallback: a missing file (a snapshot not captured yet) is a 404, not the page.
  appType: "mpa",
  plugins: [react(), tailwindcss(), liveBridge()],
  resolve: { alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) } },
  clearScreen: false,
  // 127.0.0.1 only, on a fixed port: the bridge's Host and Origin checks name this address.
  server: { host: "127.0.0.1", port: PORT, strictPort: true, open: false, watch: { ignored: ["**/src-tauri/**", "**/dist/**", "**/dist-web/**"] } },
  build: {
    outDir: "dist-web/pages",
    emptyOutDir: true,
    // Everything inline (fonts and images as data URLs, one script, one stylesheet), so the offline
    // file needs no network and works from file://.
    assetsInlineLimit: 100_000_000,
    cssCodeSplit: false,
    modulePreload: false,
    rollupOptions: { input: fileURLToPath(new URL("./web.html", import.meta.url)), output: { inlineDynamicImports: true } },
  },
  base: "./",
});
