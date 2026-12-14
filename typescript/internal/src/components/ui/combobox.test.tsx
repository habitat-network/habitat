import { render } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { Combobox, ComboboxInput } from "./combobox";

describe("ComboboxInput", () => {
  it("renders its trigger without a Base UI nativeButton warning", () => {
    const err = vi.spyOn(console, "error").mockImplementation(() => {});
    render(
      <Combobox items={["a"]}>
        <ComboboxInput aria-label="x" />
      </Combobox>,
    );
    const msgs = err.mock.calls.map((c) => String(c[0]));
    err.mockRestore();
    expect(msgs.filter((m) => m.includes("nativeButton"))).toEqual([]);
  });
});
