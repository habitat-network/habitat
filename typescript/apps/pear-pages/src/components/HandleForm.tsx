import { Form, usePage } from "@inertiajs/react";
import {
  Button,
  Field,
  FieldError,
  FieldLabel,
  Input,
} from "internal/components/ui";
import type { ReactNode } from "react";
import { fieldError, type FieldErrors } from "@/components/errors";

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
  // The page's errors rather than the form's: they also hold the ones pear
  // sent a person back to the page with from elsewhere.
  const { props } = usePage<{ errors?: FieldErrors }>();
  const error = props.errors?.handle;

  return (
    <Form action={action} method="post">
      {({ processing }) => (
        <fieldset disabled={processing} className="flex flex-col gap-4">
          {Object.entries(fields).map(([name, value]) => (
            <input key={name} type="hidden" name={name} value={value} />
          ))}
          <Field data-invalid={!!error}>
            <FieldLabel htmlFor="handle">Handle</FieldLabel>
            <Input
              id="handle"
              name="handle"
              placeholder="alice.example.com"
              autoFocus
              autoCapitalize="none"
              defaultValue={defaultHandle}
              aria-invalid={!!error}
            />
            <FieldError errors={fieldError(error)} />
          </Field>
          {children}
          <Button type="submit">
            {processing ? "Signing in..." : "Continue"}
          </Button>
        </fieldset>
      )}
    </Form>
  );
}
