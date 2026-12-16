// @vitest-environment jsdom
import { clearMocks, mockIPC } from "@tauri-apps/api/mocks";
import { afterEach, expect, it, vi } from "vitest";
import { tauriPlatform } from "./tauri";

afterEach(() => {
  clearMocks();
  vi.unstubAllEnvs();
});

it("opens the development identity provider through the local sign-in command", async () => {
  vi.stubEnv("DEV", true);
  const ipc = vi.fn();
  mockIPC(ipc);
  for (const host of ["localhost", "127.0.0.2", "[::1]"]) {
    const url = `http://${host}:8280/realms/openbox/device`;
    await tauriPlatform.openUrl(url);
    expect(ipc).toHaveBeenLastCalledWith("open_dev_login_url", { url });
  }
  await expect(tauriPlatform.openUrl("http://localhost.example/device")).rejects.toThrow();
  await expect(tauriPlatform.openUrl("http://user@localhost/device")).rejects.toThrow();
  expect(ipc).toHaveBeenCalledTimes(3);
});

it("uses the HTTPS opener in a packaged build", async () => {
  vi.stubEnv("DEV", false);
  const ipc = vi.fn();
  mockIPC(ipc);
  await expect(tauriPlatform.openUrl("http://localhost:8280/device")).rejects.toThrow();
  await tauriPlatform.openUrl("https://id.example/device");
  expect(ipc).toHaveBeenCalledExactlyOnceWith("plugin:opener|open_url", expect.objectContaining({ url: "https://id.example/device" }));
});
