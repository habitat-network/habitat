import { usePage } from "@inertiajs/react";

// FieldErrors maps a form field to the message pear sent it back with.
export type FieldErrors = Partial<Record<string, string>>;

// useFieldErrors returns the errors to show on a form: the ones its last
// submit got back, over the page's errors prop. The page's errors matter when
// pear sends a person back to the page from somewhere other than this form's
// submit, e.g. create-group after a sign-in, where the form itself has none.
export function useFieldErrors(form: { errors: FieldErrors }): FieldErrors {
  const { props } = usePage<{ errors?: FieldErrors }>();
  return { ...props.errors, ...form.errors };
}

// fieldError puts a message in the shape FieldError takes.
export function fieldError(message: string | undefined) {
  return message ? [{ message }] : undefined;
}
