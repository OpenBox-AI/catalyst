import { describe, expect, it } from "vitest";
import { fakeCli, ok } from "./harness";

const run = (cli: ReturnType<typeof fakeCli>, args: string[]) => cli.transport.run(args, undefined, () => undefined);

// The fake CLI stands in for the Rust bridge in every screen test, so it must
// refuse what the bridge's allow-list refuses; otherwise a screen can pass its
// tests while the app shows "`openbox …` does not take …".
describe("fakeCli honours the desktop allow-list", () => {
  it("accepts a call the allow-list accepts", async () => {
    const cli = fakeCli({ "config get --checker-options": ok() });
    await expect(run(cli, ["config", "get", "--checker-options"])).resolves.toMatchObject({ code: 0 });
  });

  it("refuses a flag the verb does not take, even when a route answers it", async () => {
    const cli = fakeCli({ "config get --no-such-flag": ok() });
    await expect(run(cli, ["config", "get", "--no-such-flag"])).rejects.toThrow(/does not take --no-such-flag/);
  });

  it("refuses a verb the app may not run", async () => {
    const cli = fakeCli({ "hook claude-code": ok() });
    await expect(run(cli, ["hook", "claude-code"])).rejects.toThrow(/is not a command this app runs/);
  });

  it("refuses a value outside an enumerated flag's choices", async () => {
    const cli = fakeCli({ "activity --provider vim": ok() });
    await expect(run(cli, ["activity", "--provider", "vim"])).rejects.toThrow(/not a valid value for --provider/);
  });

  it("refuses a switch given a value and a valued flag given none", async () => {
    const cli = fakeCli({ "config get --checker-options=yes": ok(), "activity --provider": ok() });
    await expect(run(cli, ["config", "get", "--checker-options=yes"])).rejects.toThrow(/not a valid value for --checker-options/);
    await expect(run(cli, ["activity", "--provider"])).rejects.toThrow(/--provider needs a value/);
  });

  it("refuses a call missing a required flag", async () => {
    const cli = fakeCli({ "init": ok() });
    await expect(run(cli, ["init"])).rejects.toThrow(/needs --provider/);
  });
});
