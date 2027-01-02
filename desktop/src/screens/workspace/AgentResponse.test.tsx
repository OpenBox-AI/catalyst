// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import AgentResponse from "./AgentResponse";

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("keeps streaming fences literal, highlights tokens and copies the exact block", async () => {
  const writeText = vi.fn().mockResolvedValue(undefined);
  vi.stubGlobal("navigator", { clipboard: { writeText } });
  const renderText = (text: string) => <AgentResponse text={text} onFile={vi.fn()} />;
  const { container, rerender } = render(renderText("**Intro**\n``"));
  const code = 'const value = "<img src=x>";\r\n// [skip](src/a.ts)\r\n';
  const partial = "**Intro**\n```ts\r\n" + code;
  rerender(renderText(partial));
  expect(container.querySelector("strong")?.textContent).toBe("Intro");
  expect(container.querySelector("pre code")?.textContent).toBe(code);
  expect(container.querySelector("code span")?.textContent).toBe("const");
  rerender(renderText(partial + "```\n- Done"));
  expect(screen.getByRole("listitem").textContent).toBe("Done");
  expect(container.querySelector("img")).toBeNull();
  expect(screen.queryByRole("button", { name: /Preview/ })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Copy code" }));
  await screen.findByText("Copied");
  expect(writeText).toHaveBeenCalledWith(code);
});

it("offers explicit project previews only, without rendering active markup or fetching images", () => {
  const onFile = vi.fn();
  const text = [
    "[read](./src/hello world.ts) [again](src/hello world.ts)", "![local](image.png)",
    "[escape](../outside) [drive](C:/secret) [UNC](//host/path) [hidden](.env)",
    "[bad](javascript:alert) ![pic](https://remote/x) [link](https://example.org)",
    "<img src='https://remote/x'><script>alert(1)</script>", "[encoded](%2e%2e/file)",
    "`[code](lib/other)`", "~~~js\n[code](lib/no)\n~~~",
  ].join("\n");
  const { container } = render(<AgentResponse text={text} onFile={onFile} />);
  expect(container.querySelector("a,img,script,iframe")).toBeNull();
  expect(onFile).not.toHaveBeenCalled();
  const buttons = screen.getAllByRole("button", { name: /^Preview/ });
  expect(buttons).toHaveLength(1);
  fireEvent.click(buttons[0]!);
  expect(onFile).toHaveBeenCalledWith("src/hello world.ts");
});

it("keeps code selectable on clipboard failure", async () => {
  vi.stubGlobal("navigator", { clipboard: { writeText: vi.fn().mockRejectedValue(new Error()) } });
  render(<AgentResponse text={"~~~\nhello"} onFile={vi.fn()} />);
  fireEvent.click(screen.getByRole("button", { name: "Copy code" }));
  await screen.findByText(/Copy failed/);
  expect(screen.getByText("hello")).toBeTruthy();
});

/** The number each item shows: its marker, or none for a bullet. */
const numbers = (container: HTMLElement) => [...container.querySelectorAll("li")].map((li) => li.getAttribute("value"));

it("keeps the numbers the agent wrote across blank lines, points and code", () => {
  const text = "1. First\n\n2. Second\n   - point\n   - another\n\n```sh\nmake\n```\n\n3. Third\n\nSome words.\n\n4. Fourth";
  const { container } = render(<AgentResponse text={text} onFile={vi.fn()} />);
  expect(numbers(container)).toEqual(["1", "2", null, null, "3", "4"]);
  const second = container.querySelector('li[value="2"]')!;
  expect([...second.querySelectorAll("ul > li")].map((li) => li.textContent)).toEqual(["point", "another"]);
  expect(container.querySelectorAll("ol")).toHaveLength(3);
});

it("keeps steps numbered when their points are not indented", () => {
  const { container } = render(<AgentResponse text={"1. One\n- a\n2. Two\n- b"} onFile={vi.fn()} />);
  expect(numbers(container)).toEqual(["1", null, "2", null]);
});

it("counts on when every step is written as 1.", () => {
  const { container } = render(<AgentResponse text={"1. One\n1. Two\n1. Three"} onFile={vi.fn()} />);
  expect(numbers(container)).toEqual(["1", "2", "3"]);
});

it("shows huge numbers and deep points without failing", () => {
  const huge = "9".repeat(400);
  const deep = Array.from({ length: 200 }, (_, i) => " ".repeat(i * 2) + "- p" + i).join("\n");
  const { container } = render(<AgentResponse text={`${huge}. Big\n\nText\n\n${deep}`} onFile={vi.fn()} />);
  expect(container.textContent).toContain(`${huge}. Big`);
  expect(container.querySelectorAll("ul li")).toHaveLength(200);
  expect(container.querySelectorAll("ul").length).toBeLessThanOrEqual(6);
});
