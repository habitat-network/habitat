import { Head, useForm } from "@inertiajs/react";
import {
  Button,
  Field,
  FieldDescription,
  FieldError,
  FieldLabel,
  Input,
} from "internal/components/ui";
import { Unplug } from "lucide-react";
import type { FormEvent } from "react";
import { fieldError, useFieldErrors } from "@/components/errors";
import { RedirectNote } from "@/components/RedirectNote";

// A legacy opensocial org's profile has a name; an org.atgrp group's about
// record has a displayName instead.
type OrgProfile = {
  name?: string;
  displayName?: string;
  description?: string;
};

type Props = {
  request: string;
  orgProfile: OrgProfile;
  clientName: string;
  clientUri: string;
  logoUri: string;
  // Who to prefill as the member signing in: the account the app said is
  // signed in. Empty for no one.
  member?: string;
  // Set when the app named the member: they can't change it, and pear
  // signs in that account.
  memberFixed?: boolean;
  // Where the answer goes; see RedirectNote.
  redirectTarget?: string;
};

// Asks who signs in for a group. pear redirects here, rather than to a login
// provider, when the account an app's request is for is a group. The member
// enters their handle; pear checks they are one and sends them on to their own
// login provider.
export default function MemberPage({
  request,
  orgProfile,
  clientName,
  clientUri,
  logoUri,
  member,
  memberFixed,
  redirectTarget,
}: Props) {
  const orgName = orgProfile.name || orgProfile.displayName || "this group";
  const form = useForm({ request, handle: member ?? "" });
  const errors = useFieldErrors(form);

  const clientInfo = clientName || clientUri;

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    form.post("/ui/authorize/member");
  };

  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title="Sign in" />
      <p>
        Approve {clientInfo} access spaces in {orgName}
      </p>
      <div className="flex flex-col items-center gap-2 text-center">
        <div className="flex min-w-0 flex-col items-center gap-1">
          {logoUri && <img src={logoUri} alt="" className="h-8 w-8 rounded" />}
          <p className="truncate font-medium">{clientName || clientUri}</p>
          {clientName && (
            <p className="truncate text-xs text-muted-foreground">
              {clientUri}
            </p>
          )}
        </div>
        <Unplug className="h-4 w-4 shrink-0 text-muted-foreground" />
        <div className="min-w-0">
          <p className="truncate font-medium">{orgName}</p>
          {orgProfile.description && (
            <p className="truncate text-xs text-muted-foreground">
              {orgProfile.description}
            </p>
          )}
        </div>
      </div>
      <p>Sign in as an admin of {orgName} to continue.</p>
      <form onSubmit={onSubmit}>
        <fieldset className="flex flex-col gap-4">
          <Field data-invalid={!!errors.handle}>
            <FieldLabel htmlFor="handle">Handle</FieldLabel>
            <Input
              id="handle"
              placeholder="handle"
              autoFocus={!member}
              name="handle"
              value={form.data.handle}
              onChange={(e) => form.setData("handle", e.target.value)}
              readOnly={form.processing || memberFixed}
              className={memberFixed ? "text-muted-foreground" : undefined}
              aria-invalid={!!errors.handle}
            />
            {memberFixed && (
              <FieldDescription>
                The account you're signed in to {clientInfo} with.
              </FieldDescription>
            )}
            <FieldError errors={fieldError(errors.handle)} />
          </Field>
          <RedirectNote target={redirectTarget} />
          <Button type="submit" disabled={form.processing}>
            {form.processing ? "Continuing..." : "Continue"}
          </Button>
        </fieldset>
      </form>
    </div>
  );
}
