import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { Checkbox } from "./checkbox";
import { Field, FieldLabel } from "./field";
import { RadioGroup, RadioGroupItem } from "./radio-group";

afterEach(cleanup);

describe("Checkbox", () => {
  it("is named by its field's label and toggles", () => {
    let checked = false;
    render(
      <Field orientation="horizontal">
        <Checkbox
          onCheckedChange={(c) => {
            checked = c;
          }}
        />
        <FieldLabel>Resources</FieldLabel>
      </Field>,
    );
    const box = screen.getByRole("checkbox", { name: "Resources" });
    expect(box.getAttribute("aria-checked")).toBe("false");
    fireEvent.click(box);
    expect(checked).toBe(true);
  });

  it("takes an explicit aria-label over its field's label", () => {
    render(
      <Field orientation="horizontal">
        <Checkbox aria-label="Allow mock" defaultChecked />
        <FieldLabel>mock</FieldLabel>
      </Field>,
    );
    expect(
      screen
        .getByRole("checkbox", { name: "Allow mock" })
        .getAttribute("aria-checked"),
    ).toBe("true");
  });
});

describe("RadioGroupItem", () => {
  it("is named by its field's label", () => {
    render(
      <RadioGroup defaultValue="all">
        <Field orientation="horizontal">
          <RadioGroupItem value="all" />
          <FieldLabel>All tools</FieldLabel>
        </Field>
        <Field orientation="horizontal">
          <RadioGroupItem value="choose" />
          <FieldLabel>Choose tools</FieldLabel>
        </Field>
      </RadioGroup>,
    );
    expect(
      screen
        .getByRole("radio", { name: "All tools" })
        .getAttribute("aria-checked"),
    ).toBe("true");
    expect(
      screen
        .getByRole("radio", { name: "Choose tools" })
        .getAttribute("aria-checked"),
    ).toBe("false");
  });
});
