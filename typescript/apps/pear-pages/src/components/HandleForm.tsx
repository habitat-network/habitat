import { useForm } from "@inertiajs/react";
import {
  Button,
  Field,
  FieldError,
  FieldLabel,
  Input,
} from "internal/components/ui";
import type { FormEvent, ReactNode } from "react";
import { fieldError, useFieldErrors } from "@/components/errors";

type HandleFormProps = {
  action: string; // where it posts
  // Sent with the handle: the request, or the path to return to.
  fields: Record<string, string>;
  defaultHandle: string;
  children?: ReactNode; // shown above the button
};

// HandleForm asks for the handle of the person signing in. pear decides what
// is wrong with it, so the field isn't required in the browser.
export function HandleForm({
  action,
  fields,
  defaultHandle,
  children,
}: HandleFormProps) {
  const form = useForm<Record<string, string>>({
    ...fields,
    handle: defaultHandle,
  });
  const errors = useFieldErrors(form);

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    form.post(action);
  };

  return (
    <form onSubmit={onSubmit}>
      <fieldset disabled={form.processing} className="flex flex-col gap-4">
        <Field data-invalid={!!errors.handle}>
          <FieldLabel htmlFor="handle">Handle</FieldLabel>
          <Input
            id="handle"
            name="handle"
            placeholder="alice.example.com"
            autoFocus
            autoCapitalize="none"
            value={form.data.handle}
            onChange={(e) => form.setData("handle", e.target.value)}
            aria-invalid={!!errors.handle}
          />
          <FieldError errors={fieldError(errors.handle)} />
        </Field>
        {children}
        <Button type="submit">
          {form.processing ? "Signing in..." : "Continue"}
        </Button>
      </fieldset>
    </form>
  );
}
