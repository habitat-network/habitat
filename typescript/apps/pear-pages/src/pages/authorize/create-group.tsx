import { Head, useForm } from "@inertiajs/react";
import {
  Button,
  Field,
  FieldDescription,
  FieldError,
  FieldLabel,
  Input,
  Textarea,
} from "internal/components/ui";
import type { FormEvent } from "react";
import { fieldError, useFieldErrors } from "@/components/errors";
import { RedirectNote } from "@/components/RedirectNote";

type Props = {
  request: string;
  clientName: string;
  clientUri: string;
  logoUri: string;
  // Who to prefill as the creator: the account the app said is signed in.
  // Empty for no one.
  creator?: string;
  // Set when the app named the creator: they can't change it, and pear
  // signs in that account.
  creatorFixed?: boolean;
  // Where the answer goes; see RedirectNote.
  redirectTarget?: string;
};

// Create-group page. pear's authorization endpoint redirects here when an
// app asks to create a group (prompt=create). The person names the group
// and gives their own handle (prefilled when the app knows it). pear then
// checks the handle is free and sends them to sign in; only once they have
// does it create the group with them as its admin and hand the app a session
// for it. A taken or invalid handle, before or after signing in, brings them
// back here with the problem shown on its field (or, under "form", for the
// form as a whole).
export default function CreateGroupPage({
  request,
  clientName,
  clientUri,
  logoUri,
  creator,
  creatorFixed,
  redirectTarget,
}: Props) {
  const form = useForm({
    request,
    displayName: "",
    handle: "",
    description: "",
    creator: creator ?? "",
  });
  const errors = useFieldErrors(form);
  const hasErrors = Object.values(errors).some(Boolean);
  const client = clientName || clientUri;

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    form.post("/ui/authorize/create-group");
  };

  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title="Create a group" />
      <div className="flex items-center gap-2">
        {logoUri && <img src={logoUri} alt="" className="h-8 w-8 rounded" />}
        <p className="font-medium">
          {client} wants to create an Atmosphere Group
        </p>
      </div>
      <p className="text-sm text-muted-foreground">
        Habitat uses the{" "}
        <a
          href="https://www.atmospheregroups.org/"
          className="underline underline-offset-2 hover:text-foreground"
        >
          Atmosphere Groups standard
        </a>{" "}
        to host your group and manages members and access. You can move to
        another provider at any time.
      </p>
      <form onSubmit={onSubmit}>
        <fieldset className="flex flex-col gap-4">
          <Field data-invalid={!!errors.displayName}>
            <FieldLabel htmlFor="displayName">Group name</FieldLabel>
            <Input
              id="displayName"
              name="displayName"
              required
              autoFocus={!hasErrors}
              value={form.data.displayName}
              onChange={(e) => form.setData("displayName", e.target.value)}
              aria-invalid={!!errors.displayName}
            />
            <FieldError errors={fieldError(errors.displayName)} />
          </Field>
          <Field data-invalid={!!errors.handle}>
            <FieldLabel htmlFor="handle">Group handle</FieldLabel>
            <Input
              id="handle"
              name="handle"
              required
              pattern="[a-zA-Z0-9]+"
              maxLength={32}
              autoFocus={!!errors.handle}
              value={form.data.handle}
              onChange={(e) => form.setData("handle", e.target.value)}
              aria-invalid={!!errors.handle}
            />
            {errors.handle ? (
              <FieldError errors={fieldError(errors.handle)} />
            ) : (
              <FieldDescription>
                Letters and digits. This shows up as{" "}
                <span className="whitespace-nowrap">
                  {form.data.handle.trim() || "mygroup"}.id.habitat.network
                </span>
              </FieldDescription>
            )}
          </Field>
          <Field>
            <FieldLabel htmlFor="description">Description</FieldLabel>
            <Textarea
              id="description"
              name="description"
              value={form.data.description}
              onChange={(e) => form.setData("description", e.target.value)}
            />
          </Field>
          <Field data-invalid={!!errors.creator}>
            <FieldLabel htmlFor="creator">Your handle</FieldLabel>
            <p className="text-sm text-muted-foreground">
              You'll be the group's admin. Sign in with your AT Protocol handle.
            </p>
            <Input
              id="creator"
              name="creator"
              placeholder="alice.example.com"
              value={creatorFixed ? (creator ?? "") : form.data.creator}
              onChange={(e) => form.setData("creator", e.target.value)}
              readOnly={creatorFixed}
              className={creatorFixed ? "text-muted-foreground" : undefined}
              autoFocus={!!errors.creator}
              aria-invalid={!!errors.creator}
              required
            />
            {creatorFixed && (
              <FieldDescription>
                The account you're signed in to {client} with.
              </FieldDescription>
            )}
            <FieldError errors={fieldError(errors.creator)} />
          </Field>
          <FieldError errors={fieldError(errors.form)} />
          <RedirectNote target={redirectTarget} />
          <Button type="submit" disabled={form.processing}>
            {form.processing ? "Continuing..." : "Create group"}
          </Button>
        </fieldset>
      </form>
    </div>
  );
}
