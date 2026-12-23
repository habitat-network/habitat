import { Head, useForm } from "@inertiajs/react";
import { Button, Field, FieldLabel, Input } from "internal/components/ui";
import type { FormEvent } from "react";
import {
  type CredentialField,
  CredentialFields,
} from "@/components/CredentialFields";

// The connection page: an app links a person here to connect an account, for
// an org or for themselves. pear (internal/oauthserver,
// OAuthServer.connectPage) has checked everything the link asked for.
type Props = {
  person: { did: string; handle: string };
  org: { did: string; name: string };
  provider: { id: string; name: string };
  owner: "org" | "member";
  // Whose OAuth app a redirect provider signs in through.
  using: "habitat" | "org";
  reconnect: boolean;
  // The new connection's default name; empty for a reconnect.
  name: string;
  kind: "form" | "redirect";
  fields: CredentialField[];
  // The host of the app the person goes back to; empty for none.
  returnHost: string;
  // The link's query, pinned to person, which the form posts back.
  query: string;
  // The account chooser, returning here.
  switchAccount: string;
  // This page's URL, where signing out returns to.
  self: string;
  // A failed submit, and the non-secret values it was made with.
  error?: string;
  values?: Record<string, string>;
};

export default function ConnectPage({
  person,
  org,
  provider,
  owner,
  using,
  reconnect,
  name,
  kind,
  fields,
  returnHost,
  query,
  switchAccount,
  self,
  error,
  values,
}: Props) {
  const form = useForm<{ name: string; values: Record<string, string> }>({
    name,
    // A secret is never filled in from the server.
    values: Object.fromEntries(
      fields
        .filter((f) => !f.secret)
        .map((f) => [f.name, values?.[f.name] ?? ""])
        .filter(([, value]) => value),
    ),
  });
  const cancel = useForm({ cancel: true });
  const signOut = useForm({ did: person.did, return: self });
  const action = `/ui/connections/connect?${query}`;
  const app = using === "org" ? `${org.name}'s own` : "Habitat's";
  const processing = form.processing || cancel.processing;

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    form.post(action);
  };

  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title={`Connect ${provider.name}`} />
      <div className="flex flex-wrap items-center gap-2 text-sm text-muted-foreground">
        <span className="mr-auto break-all">
          {`Signed in as ${person.handle}`}
        </span>
        <a href={switchAccount} className="underline underline-offset-4">
          Switch account
        </a>
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={signOut.processing}
          onClick={() => signOut.post("/ui/session/sign-out")}
        >
          Sign out
        </Button>
      </div>
      <h1 className="text-2xl font-semibold break-words">
        Connect {provider.name} to {org.name}
      </h1>
      <div className="flex flex-col text-sm text-muted-foreground">
        <span>
          {owner === "org" ? "For: the whole organization" : "For: you"}
        </span>
        {/* A form provider has no vendor app to name. */}
        {kind === "redirect" && (
          <span>{`Using: ${app} ${provider.name} app`}</span>
        )}
      </div>
      {error && (
        <p role="alert" className="text-sm text-destructive">
          {error}
        </p>
      )}
      <form onSubmit={onSubmit}>
        <fieldset disabled={processing} className="flex flex-col gap-4">
          {!reconnect && (
            <Field>
              <FieldLabel htmlFor="name">Name</FieldLabel>
              <Input
                id="name"
                name="name"
                required
                value={form.data.name}
                onChange={(e) => form.setData("name", e.target.value)}
              />
            </Field>
          )}
          <CredentialFields
            idPrefix="connect"
            fields={fields}
            values={form.data.values}
            onChange={(field, value) =>
              form.setData("values", { ...form.data.values, [field]: value })
            }
          />
          <Button type="submit">
            {kind === "redirect" ? `Continue to ${provider.name}` : "Connect"}
          </Button>
        </fieldset>
      </form>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={processing}
          onClick={() => cancel.post(action)}
        >
          Cancel
        </Button>
        {returnHost && (
          <span className="text-xs text-muted-foreground">
            {`You will return to ${returnHost}`}
          </span>
        )}
      </div>
    </div>
  );
}
