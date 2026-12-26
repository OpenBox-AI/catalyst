// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ev, fail, fakeCli, mismatch, ok, renderWith } from "../testing/harness";
import { Button } from "../ui/controls";
import { ConnectOrganization } from "./SignIn";

const deviceFlow = {
  lines: [
    ev("device_code", { verification_uri: "https://id.openbox.ai/device", user_code: "WXYZ-1234", expires_in: 600 }),
    ev("waiting"),
    ev("saved_login", { organization: "openbox.ai" }),
    ev("result", { ok: true }),
  ],
};

const form = () => screen.getByRole("dialog", { name: "Connect your organization" });
const selfHosted = () => fireEvent.click(within(form()).getByRole("checkbox", { name: "Self-hosted" }));

describe("Connect your organization", () => {
  it("submits the hosted endpoints and organization, then waits in Finish Signing In with the browser's code", async () => {
    const cli = fakeCli({ auth: deviceFlow });
    const finishLogin = cli.hold("auth", "afterOutput");
    const onSignedIn = vi.fn();
    const { platform } = renderWith(<ConnectOrganization onClose={() => undefined} onSignedIn={onSignedIn} />, cli);
    // Cancel first, the primary trailing, and nothing to continue with until the organization is named.
    expect(within(form()).getAllByRole("button").map((b) => b.textContent).slice(-2)).toEqual(["Cancel", "Continue"]);
    expect(within(form()).getByRole<HTMLButtonElement>("button", { name: "Continue" }).disabled).toBe(true);
    fireEvent.change(within(form()).getByLabelText("Organization"), { target: { value: " openbox.ai " } });
    fireEvent.click(within(form()).getByRole("button", { name: "Continue" }));
    const finish = await screen.findByRole("dialog", { name: "Finish signing in" });
    expect(within(finish).getByText("WXYZ-1234")).toBeTruthy();
    expect(within(finish).getByText("Waiting for the sign-in in your browser…")).toBeTruthy();
    fireEvent.click(within(finish).getByRole("button", { name: "Open browser" }));
    expect(platform.openUrl).toHaveBeenCalledWith("https://id.openbox.ai/device");
    expect(onSignedIn).not.toHaveBeenCalled();
    finishLogin();
    await waitFor(() => expect(onSignedIn).toHaveBeenCalled());
    expect(cli.argsOf()).toEqual(["auth"]);
    expect(JSON.parse(cli.calls[0]!.stdin!)).toEqual({
      backend_url: "https://api.openbox.ai", core_url: "https://core.openbox.ai", organization: "openbox.ai",
    });
  });

  it("asks a self-hosted company for both addresses instead of the organization, and sends them on stdin", async () => {
    const cli = fakeCli({ auth: ok() });
    const done = vi.fn();
    renderWith(<ConnectOrganization onClose={() => undefined} onSignedIn={done} />, cli);
    selfHosted();
    expect(within(form()).queryByLabelText("Organization")).toBeNull();
    fireEvent.change(within(form()).getByLabelText("Dashboard address"), { target: { value: "https://ob.acme.test" } });
    expect(within(form()).getByRole<HTMLButtonElement>("button", { name: "Continue" }).disabled).toBe(true);
    fireEvent.change(within(form()).getByLabelText("Data address"), { target: { value: "https://core.acme.test" } });
    fireEvent.click(within(form()).getByRole("button", { name: "Continue" }));
    await waitFor(() => expect(done).toHaveBeenCalled());
    expect(JSON.parse(cli.calls[0]?.stdin ?? "{}")).toEqual({ organization: "", backend_url: "https://ob.acme.test", core_url: "https://core.acme.test" });
  });

  it("refuses an address that is not https", async () => {
    const cli = fakeCli({});
    renderWith(<ConnectOrganization onClose={() => undefined} onSignedIn={() => undefined} />, cli);
    selfHosted();
    fireEvent.change(within(form()).getByLabelText("Dashboard address"), { target: { value: "http://ob.acme.test" } });
    fireEvent.change(within(form()).getByLabelText("Data address"), { target: { value: "https://core.acme.test" } });
    fireEvent.click(within(form()).getByRole("button", { name: "Continue" }));
    expect((await screen.findByRole("alert")).textContent).toMatch(/must start with https/);
    expect(cli.calls).toHaveLength(0);
  });

  it("signs in again with the hosted endpoints once an existing self-hosted configuration is deselected", async () => {
    const cli = fakeCli({ auth: ok() });
    renderWith(<ConnectOrganization again initialBackend="https://api.example" initialCore="https://core.example" onClose={() => undefined} onSignedIn={() => undefined} />, cli);
    const dialog = screen.getByRole("dialog", { name: "Sign in again" });
    const box = within(dialog).getByRole("checkbox", { name: "Self-hosted" });
    expect(box.getAttribute("aria-checked")).toBe("true");
    fireEvent.click(box);
    fireEvent.change(within(dialog).getByLabelText("Organization"), { target: { value: "acme" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Continue" }));
    await waitFor(() => expect(JSON.parse(cli.calls[0]!.stdin!)).toMatchObject({ backend_url: "https://api.openbox.ai", core_url: "https://core.openbox.ai" }));
  });

  it("relinks registered agents, with the browser step-up in Finish Signing In", async () => {
    const cli = fakeCli({
      auth: ok(),
      "auth --login": { lines: [ev("open_url", { url: "https://id.openbox.ai/step-up", expires_in: 300 }), ev("result", { ok: true })] },
    });
    const finishLink = cli.hold("auth --login", "afterOutput");
    const done = vi.fn();
    const { platform } = renderWith(<ConnectOrganization again linkRegistered onClose={() => undefined} onSignedIn={done} />, cli);
    fireEvent.change(screen.getByLabelText("Organization"), { target: { value: "acme" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const finish = await screen.findByRole("dialog", { name: "Finish signing in" });
    fireEvent.click(within(finish).getByRole("button", { name: "Open browser" }));
    expect(platform.openUrl).toHaveBeenCalledWith("https://id.openbox.ai/step-up");
    finishLink();
    await waitFor(() => expect(done).toHaveBeenCalled());
    expect(cli.argsOf()).toEqual(["auth", "auth --login"]);
  });

  it("shows a CLI error in the form", async () => {
    const cli = fakeCli({ auth: fail("missing_input", "organization is required") });
    renderWith(<ConnectOrganization onClose={() => undefined} onSignedIn={() => undefined} />, cli);
    fireEvent.change(screen.getByLabelText("Organization"), { target: { value: "acme" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect((await within(form()).findByRole("alert")).textContent).toContain("organization is required");
  });

  it("explains a schema mismatch", async () => {
    renderWith(<ConnectOrganization onClose={() => undefined} onSignedIn={() => undefined} />, fakeCli({ auth: mismatch }));
    fireEvent.change(screen.getByLabelText("Organization"), { target: { value: "acme" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect((await screen.findByRole("alert")).textContent).toContain("Parts of Catalyst are out of step.");
  });

  it("locks every field and answer while signing in", async () => {
    const cli = fakeCli({ auth: ok() });
    const release = cli.hold("auth");
    const done = vi.fn();
    renderWith(<ConnectOrganization again initialBackend="https://api.example" initialCore="https://core.example" onClose={() => undefined} onSignedIn={done} />, cli);
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await waitFor(() => expect((screen.getByLabelText("Dashboard address") as HTMLInputElement).disabled).toBe(true));
    expect((screen.getByRole("checkbox") as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByLabelText("Data address") as HTMLInputElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "Cancel" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "Continue" }) as HTMLButtonElement).disabled).toBe(true);
    release();
    await waitFor(() => expect(done).toHaveBeenCalled());
  });

  it("stops the CLI's sign-in when cancelled while the browser step waits", async () => {
    const cli = fakeCli({ auth: { lines: [deviceFlow.lines[0]!, ev("waiting")] } });
    const release = cli.hold("auth", "afterOutput");
    const onClose = vi.fn();
    const onSignedIn = vi.fn();
    renderWith(<ConnectOrganization onClose={onClose} onSignedIn={onSignedIn} />, cli);
    fireEvent.change(within(form()).getByLabelText("Organization"), { target: { value: "openbox.ai" } });
    fireEvent.click(within(form()).getByRole("button", { name: "Continue" }));
    const finish = await screen.findByRole("dialog", { name: "Finish signing in" });
    expect(cli.calls[0]!.signal?.aborted).toBe(false);
    fireEvent.click(within(finish).getByRole("button", { name: "Cancel" }));
    expect(cli.calls[0]!.signal?.aborted).toBe(true);
    expect(onClose).toHaveBeenCalledOnce();
    release();
    await waitFor(() => expect(cli.calls).toHaveLength(1));
    expect(onSignedIn).not.toHaveBeenCalled();
  });

  it("stops offering Cancel once the CLI is saving the sign-in, which it always finishes", async () => {
    const cli = fakeCli({ auth: { lines: [deviceFlow.lines[0]!, ev("saving_login", { organization: "openbox.ai" })] } });
    const release = cli.hold("auth", "afterOutput");
    renderWith(<ConnectOrganization onClose={() => undefined} onSignedIn={() => undefined} />, cli);
    fireEvent.change(within(form()).getByLabelText("Organization"), { target: { value: "openbox.ai" } });
    fireEvent.click(within(form()).getByRole("button", { name: "Continue" }));
    const finish = await screen.findByRole("dialog", { name: "Finish signing in" });
    await waitFor(() => expect(within(finish).getByRole<HTMLButtonElement>("button", { name: "Cancel" }).disabled).toBe(true));
    expect(cli.calls[0]!.signal?.aborted).toBe(false);
    release();
  });

  it("cancels without signing in", () => {
    const cli = fakeCli({});
    const onClose = vi.fn();
    renderWith(<ConnectOrganization onClose={onClose} onSignedIn={() => undefined} />, cli);
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(onClose).toHaveBeenCalledOnce();
    expect(cli.calls).toHaveLength(0);
  });

  it.skip("returns to the form when the browser wait is cancelled, runs nothing after it and ignores its outcome", async () => {
    const cli = fakeCli({ auth: deviceFlow });
    const finishLogin = cli.hold("auth", "afterOutput");
    const onSignedIn = vi.fn();
    const onClose = vi.fn();
    renderWith(<ConnectOrganization onClose={onClose} onSignedIn={onSignedIn} />, cli);
    fireEvent.change(within(form()).getByLabelText("Organization"), { target: { value: "openbox.ai" } });
    fireEvent.click(within(form()).getByRole("button", { name: "Continue" }));
    const finish = await screen.findByRole("dialog", { name: "Finish signing in" });
    fireEvent.click(within(finish).getByRole("button", { name: "Cancel" }));
    expect(onClose).not.toHaveBeenCalled();
    expect((within(form()).getByLabelText("Organization") as HTMLInputElement).value).toBe("openbox.ai");
    expect(form().textContent).toContain("Sign-in cancelled. Your agents, rules and sharing settings are unchanged.");
    // The open sign-in cannot be stopped, so a second one waits for it to end.
    expect(within(form()).getByRole<HTMLButtonElement>("button", { name: "Continue" }).disabled).toBe(true);
    finishLogin();
    await waitFor(() => expect(within(form()).getByRole<HTMLButtonElement>("button", { name: "Continue" }).disabled).toBe(false));
    expect(onSignedIn).not.toHaveBeenCalled();
    expect(cli.argsOf()).toEqual(["auth"]);
  });

  it.each([
    ["denied", fail("login_failed", "login failed: access denied\n  No login was written.")],
    ["expired", fail("login_failed", "login failed: the device code expired\n  No login was written.")],
  ])("stays on the form when the sign-in is %s, and runs nothing after it", async (_, reply) => {
    const cli = fakeCli({ auth: reply });
    const onSignedIn = vi.fn();
    renderWith(<ConnectOrganization onClose={() => undefined} onSignedIn={onSignedIn} review={() => <p>review</p>} />, cli);
    fireEvent.change(within(form()).getByLabelText("Organization"), { target: { value: "acme" } });
    fireEvent.click(within(form()).getByRole("button", { name: "Continue" }));
    expect((await within(form()).findByRole("alert")).textContent).toContain("No login was written.");
    expect(form().textContent).toContain("Your agents, rules and sharing settings are unchanged.");
    expect(screen.queryByText("review")).toBeNull();
    expect(onSignedIn).not.toHaveBeenCalled();
    expect(cli.argsOf()).toEqual(["auth"]);
  });

  it("refuses a sign-in that reached another organization, and links nothing", async () => {
    const cli = fakeCli({ auth: { lines: [ev("saved_login", { organization: "globex", backend_url: "https://api.openbox.ai", core_url: "https://core.openbox.ai" }), ev("result", { ok: true })] } });
    const onSignedIn = vi.fn();
    renderWith(<ConnectOrganization linkRegistered onClose={() => undefined} onSignedIn={onSignedIn} />, cli);
    fireEvent.change(within(form()).getByLabelText("Organization"), { target: { value: "acme" } });
    fireEvent.click(within(form()).getByRole("button", { name: "Continue" }));
    expect((await within(form()).findByRole("alert")).textContent).toContain("You signed in to globex, not acme.");
    expect(onSignedIn).not.toHaveBeenCalled();
    expect(cli.argsOf()).toEqual(["auth"]);
  });

  it("shows the review with the organization auth saved, and Back returns to the form as filled in", async () => {
    const cli = fakeCli({ auth: { lines: [ev("saved_login", { organization: "acme", backend_url: "https://api.openbox.ai", core_url: "https://core.openbox.ai" }), ev("result", { ok: true })] } });
    const onSignedIn = vi.fn();
    renderWith(
      <ConnectOrganization
        onClose={() => undefined}
        onSignedIn={onSignedIn}
        review={(signedIn, back) => <Button onClick={back}>{`Review ${signedIn.organization} at ${signedIn.backendUrl}`}</Button>}
      />,
      cli,
    );
    fireEvent.change(within(form()).getByLabelText("Organization"), { target: { value: "ACME" } });
    fireEvent.click(within(form()).getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("button", { name: "Review acme at https://api.openbox.ai" }));
    expect((within(form()).getByLabelText("Organization") as HTMLInputElement).value).toBe("ACME");
    expect(onSignedIn).not.toHaveBeenCalled();
    expect(cli.argsOf()).toEqual(["auth"]);
  });
});
