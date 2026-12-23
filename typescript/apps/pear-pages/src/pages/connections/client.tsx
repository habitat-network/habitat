import { Head, useForm } from "@inertiajs/react";
import { Button } from "internal/components/ui";
import type { FormEvent } from "react";
import {
  type CredentialField,
  CredentialFields,
} from "@/components/CredentialFields";
import { SignedInAs } from "@/components/SignedInAs";

// The client page: an org admin enters or removes the org's own app at a
// vendor, which its connections then sign in through. pear
// (internal/oauthserver, OAuthServer.clientPage) has checked everything the
// link asked for.
type Props = {
  person: { did: string; handle: string };
  org: { did: string; name: string };
  provider: { id: string; name: string };
  // The vendor app, which several providers may share.
  app: string;
  // What the vendor's app must allow sending people back to.
  redirectUris: string[];
  // The org's own app, if it has one.
  current?: { clientId: string };
  // set says a secret is stored for the field.
  fields: (CredentialField & { set: boolean })[];
  // The host of the app the person goes back to; empty for none.
  returnHost: string;
  // The link's query, pinned to person, which the form posts back.
  query: string;
  // The account chooser, returning here.
  switchAccount: string;
  // This page's URL, where signing out returns to.
  self: string;
  // A failed submit, the non-secret values it was made with, and the names of
  // the connections in its way.
  error?: string;
  values?: Record<string, string>;
  inUse?: string[];
};

export default function ClientPage({
  person,
  org,
  provider,
  app,
  redirectUris,
  current,
  fields,
  returnHost,
  query,
  switchAccount,
  self,
  error,
  values,
  inUse,
}: Props) {
  const form = useForm<{ values: Record<string, string> }>({
    // A secret is never filled in from the server.
    values: Object.fromEntries(
      fields
        .filter((f) => !f.secret)
        .map((f) => [
          f.name,
          values?.[f.name] ??
            (f.name === "client_id" ? current?.clientId : undefined) ??
            "",
        ])
        .filter(([, value]) => value),
    ),
  });
  const remove = useForm({ remove: true });
  const cancel = useForm({ cancel: true });
  const action = `/ui/connections/client?${query}`;
  const processing = form.processing || remove.processing || cancel.processing;

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    form.post(action);
  };

  const onRemove = () => {
    if (window.confirm(`Remove ${org.name}'s own ${provider.name} app?`)) {
      remove.post(action);
    }
  };

  const hint = (f: CredentialField) => {
    if (!current || !f.secret) return undefined;
    return fields.some((g) => g.name === f.name && g.set)
      ? "Leave blank to keep the current secret"
      : "Not set";
  };

  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title={`${provider.name} app`} />
      <SignedInAs person={person} switchAccount={switchAccount} self={self} />
      <h1 className="text-2xl font-semibold break-words">
        {org.name}'s own {provider.name} app
      </h1>
      <div className="flex flex-col gap-1 text-sm text-muted-foreground">
        <span>{`Register these redirect URIs in your ${app} app:`}</span>
        {redirectUris.map((uri) => (
          <code key={uri} className="break-all select-all">
            {uri}
          </code>
        ))}
      </div>
      {current && (
        <p className="text-sm break-all">
          {`Current client ID: ${current.clientId}`}
        </p>
      )}
      {error && (
        <div role="alert" className="text-sm text-destructive">
          <p>{error}</p>
          {inUse && inUse.length > 0 && (
            <ul className="list-disc pl-5">
              {inUse.map((name, i) => (
                // Members' connections may share a name.
                // biome-ignore lint/suspicious/noArrayIndexKey: never reordered
                <li key={i}>{name}</li>
              ))}
            </ul>
          )}
        </div>
      )}
      <form onSubmit={onSubmit}>
        <fieldset disabled={processing} className="flex flex-col gap-4">
          <CredentialFields
            idPrefix="client"
            fields={fields}
            values={form.data.values}
            hint={hint}
            onChange={(field, value) =>
              form.setData("values", { ...form.data.values, [field]: value })
            }
          />
          <Button type="submit">Save</Button>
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
        {current && (
          <Button
            type="button"
            variant="destructive"
            size="sm"
            disabled={processing}
            onClick={onRemove}
          >
            Remove app
          </Button>
        )}
        {returnHost && (
          <span className="text-xs text-muted-foreground">
            {`You will return to ${returnHost}`}
          </span>
        )}
      </div>
    </div>
  );
}
