// @vitest-environment jsdom
import {
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { McpServerPicker } from "./McpServerPicker";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const servers = [
  { name: "mock", description: "A mock server" },
  { name: "other", description: "" },
];

function scopes(container: HTMLElement): string[] {
  return [
    ...container.querySelectorAll<HTMLInputElement>('input[name="scope"]'),
  ].map((i) => i.value);
}

const isChecked = (el: HTMLElement) => el.getAttribute("aria-checked");

describe("McpServerPicker", () => {
  it("grants every app by default", () => {
    const { container } = render(<McpServerPicker servers={servers} />);
    expect(isChecked(screen.getByRole("radio", { name: "All apps" }))).toBe(
      "true",
    );
    expect(scopes(container)).toEqual([
      "mcp_tool:*",
      "mcp_res:*",
      "mcp_prompt:*",
    ]);
  });

  it("grants nothing when choosing apps and checking none", () => {
    const { container } = render(<McpServerPicker servers={servers} />);
    fireEvent.click(screen.getByRole("radio", { name: "Choose apps" }));
    expect(scopes(container)).toEqual([]);
  });

  it("grants picked tools, as the e2e test picks them", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        Response.json({
          tools: [
            { name: "echo", description: "" },
            { name: "add", description: "" },
          ],
        }),
      ),
    );
    const { container } = render(<McpServerPicker servers={servers} />);
    fireEvent.click(screen.getByRole("radio", { name: "Choose apps" }));
    const mock = screen.getByRole("group", { name: "mock" });
    fireEvent.click(within(mock).getByRole("checkbox", { name: "Allow mock" }));
    expect(scopes(container)).toEqual([
      "mcp_tool:mock?tools=*",
      "mcp_res:mock",
      "mcp_prompt:mock",
    ]);

    fireEvent.click(within(mock).getByRole("radio", { name: "Choose tools" }));
    fireEvent.click(
      await within(mock).findByRole("checkbox", { name: "echo" }),
    );
    fireEvent.click(within(mock).getByRole("checkbox", { name: "Resources" }));
    expect(
      isChecked(within(mock).getByRole("checkbox", { name: "Resources" })),
    ).toBe("false");
    expect(scopes(container)).toEqual([
      "mcp_tool:mock?tools=echo",
      "mcp_prompt:mock",
    ]);
    expect(fetch).toHaveBeenCalledWith("/oauth/consent/mcp-tools?server=mock");
  });

  it("falls back to all tools when the tool list can't load", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(null, { status: 502 })),
    );
    render(<McpServerPicker servers={servers} />);
    fireEvent.click(screen.getByRole("radio", { name: "Choose apps" }));
    const mock = screen.getByRole("group", { name: "mock" });
    fireEvent.click(within(mock).getByRole("checkbox", { name: "Allow mock" }));
    fireEvent.click(within(mock).getByRole("radio", { name: "Choose tools" }));
    await within(mock).findByText("Couldn't load this app's tools");
    expect(
      isChecked(within(mock).getByRole("radio", { name: "All tools" })),
    ).toBe("true");
  });
});
