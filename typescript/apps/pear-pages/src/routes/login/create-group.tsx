import {
  Button,
  Field,
  FieldDescription,
  FieldLabel,
  Input,
  Textarea,
} from "internal/components/ui";
import { pageTitle } from "@/components/Brand";
import { createFileRoute } from "@tanstack/react-router";
import { useState } from "react";

type CreateGroupInfo = {
  clientName: string;
  clientUri: string;
  logoUri: string;
  // Who to prefill as the creator: the account the app said is signed in,
  // or whoever last signed in through pear. Empty when pear knows no one.
  creator?: string;
};

// Create-group page. pear's authorization endpoint redirects here when an
// app asks to create a group (prompt=create). The person names the group
// and gives their own handle (prefilled when the app or pear knows it); the
// same endpoint sends them to sign in, then
// creates the group with them as its admin and hands the app a session for
// it.
export const Route = createFileRoute("/login/create-group")({
  head: () => pageTitle("Create a group"),
  loader: async (): Promise<CreateGroupInfo> => {
    const res = await fetch("/oauth/create-group");
    if (!res.ok) throw new Error("This sign-in request has expired");
    return (await res.json()) as CreateGroupInfo;
  },
  component: CreateGroupPage,
});

function CreateGroupPage() {
  const { clientName, clientUri, logoUri, creator } = Route.useLoaderData();
  const [submitting, setSubmitting] = useState(false);
  const client = clientName || clientUri;

  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <div className="flex items-center gap-2">
        {logoUri && <img src={logoUri} alt="" className="h-8 w-8 rounded" />}
        <p className="font-medium">{client} wants to create a group</p>
      </div>
      <p className="text-sm text-muted-foreground">
        You'll be its admin. Sign in with your own account to continue.
      </p>
      <form
        method="POST"
        action="/oauth/create-group"
        onSubmit={() => setSubmitting(true)}
      >
        {/* Not disabled while submitting: a disabled fieldset's fields
            are left out of the form data the browser sends. */}
        <fieldset className="flex flex-col gap-4">
          <Field>
            <FieldLabel htmlFor="displayName">Group name</FieldLabel>
            <Input id="displayName" name="displayName" required autoFocus />
          </Field>
          <Field>
            <FieldLabel htmlFor="handle">Group handle</FieldLabel>
            <Input
              id="handle"
              name="handle"
              required
              pattern="[a-zA-Z0-9][a-zA-Z0-9\-]*"
            />
            <FieldDescription>
              Letters, digits and dashes. It's part of the group's address.
            </FieldDescription>
          </Field>
          <Field>
            <FieldLabel htmlFor="description">Description</FieldLabel>
            <Textarea id="description" name="description" />
          </Field>
          <Field>
            <FieldLabel htmlFor="creator">Your handle</FieldLabel>
            <Input
              id="creator"
              name="creator"
              placeholder="alice.example.com"
              defaultValue={creator ?? ""}
              required
            />
          </Field>
          <Button type="submit" disabled={submitting}>
            {submitting ? "Continuing..." : "Create group"}
          </Button>
        </fieldset>
      </form>
    </div>
  );
}
