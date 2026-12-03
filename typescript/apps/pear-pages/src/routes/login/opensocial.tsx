import {
  Button,
  Field,
  FieldDescription,
  FieldLabel,
  Input,
} from "internal/components/ui";
import { pageTitle } from "@/components/Brand";
import { createFileRoute } from "@tanstack/react-router";
import { Unplug } from "lucide-react";
import { useState } from "react";

// A legacy opensocial org's profile has a name; an org.atgrp group's about
// record has a displayName instead.
type OrgProfile = {
  name?: string;
  displayName?: string;
  description?: string;
};

type OpensocialLoginInfo = {
  orgProfile: OrgProfile;
  clientName: string;
  clientUri: string;
  logoUri: string;
  // Who to prefill as the member signing in: the account the app said is
  // signed in, or whoever last signed in through pear. Empty for no one.
  member?: string;
  // Set when the app named the member: they can't change it, and pear
  // signs in that account.
  memberFixed?: boolean;
};

// Opensocial org sign-in page. pear's authorization endpoint redirects here
// when the identity being signed into is an opensocial org, rather than
// starting a login provider directly. The admin enters their handle; the
// same endpoint verifies their admin membership and, on success, redirects
// on to their PDS to complete the login.
export const Route = createFileRoute("/login/opensocial")({
  head: () => pageTitle("Sign in"),
  loader: async (): Promise<OpensocialLoginInfo> => {
    const res = await fetch("/oauth/opensocial");
    if (!res.ok) throw new Error("Failed to load org profile");
    return (await res.json()) as OpensocialLoginInfo;
  },
  component: OpensocialLoginPage,
});

function OpensocialLoginPage() {
  const { orgProfile, clientName, clientUri, logoUri, member, memberFixed } =
    Route.useLoaderData();
  const orgName = orgProfile.name || orgProfile.displayName || "this group";
  const [submitting, setSubmitting] = useState(false);

  const clientInfo = clientName || clientUri;

  return (
    <div className="flex w-full max-w-md flex-col gap-4">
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
      <form
        method="POST"
        action="/oauth/opensocial"
        onSubmit={() => setSubmitting(true)}
      >
        <fieldset className="flex flex-col gap-4">
          <Field>
            <FieldLabel>Handle</FieldLabel>
            <Input
              placeholder="handle"
              autoFocus={!member}
              name="handle"
              required
              defaultValue={member ?? ""}
              readOnly={submitting || memberFixed}
              className={memberFixed ? "text-muted-foreground" : undefined}
            />
            {memberFixed && (
              <FieldDescription>
                The account you're signed in to {clientInfo} with.
              </FieldDescription>
            )}
          </Field>
          <Button type="submit" disabled={submitting}>
            {submitting ? "Continuing..." : "Continue"}
          </Button>
        </fieldset>
      </form>
    </div>
  );
}
