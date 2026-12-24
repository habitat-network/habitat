import { Head, useForm } from "@inertiajs/react";
import { Button, Field, FieldLabel, Input } from "internal/components/ui";
import { type FormEvent, useState } from "react";
import { SignedInBar } from "@/components/SignedInBar";

// The connection page (internal/oauthserver, connectionPage): an app links
// here so a member connects an account for their org, or for themselves,
// without any secret passing through the app. pear has already checked the
// link; posting it back with what the member entered connects the account,
// by the provider's form or by sending the member to the provider.

// ConnectLink is the link's parameters, which the form posts back as they
// came for pear to check again.
export type ConnectLink = {
  provider: string;
  org: string;
  owner: string;
  reconnect: string;
  client_id: string;
  return_to: string;
  login_hint: string;
  share: string;
  login_host: string;
};

export type ConnectField = {
  name: string;
  label: string;
  secret: boolean;
  optional: boolean;
};

export type ConnectProps = {
  link: ConnectLink;
  signedInAs: string;
  signOutReturn: string;
  provider: string;
  providerName: string;
  orgName: string;
  owner: "org" | "member";
  reconnect: boolean;
  kind: "form" | "redirect";
  // Whose app a redirect provider signs in through; "" for a form.
  using: "" | "habitat" | "org";
  fields: ConnectField[];
  // The connection's name to start from.
  name: string;
  // Whether the member may let the org's connectors read with it, and
  // whether that starts ticked.
  shareable: boolean;
  share: boolean;
  // The host the member signs in at when it is not the provider's usual one,
  // else "". Someone else may have written the link, so the member is told.
  loginHost: string;
  // The host the member goes back to, "" for pear's own Done page.
  returnHost: string;
  // Where Cancel goes.
  cancel: string;
  // A failed submit: its message, and the non-secret values to fill back in.
  error?: { message: string; name: string; values: Record<string, string> };
};

export default function ConnectPage(props: ConnectProps) {
  const {
    link,
    providerName,
    orgName,
    owner,
    reconnect,
    kind,
    fields,
    shareable,
    error,
  } = props;
  const [values, setValues] = useState<Record<string, string>>(
    () => error?.values ?? {},
  );
  const [name, setName] = useState(error?.name || props.name);
  const [shared, setShared] = useState(props.share);
  const form = useForm({});
  form.transform(() => ({ ...link, name, shared, values }));
  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    form.post("/ui/connections/connect");
  };
  const verb = reconnect ? "Reconnect" : "Connect";
  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title={`${verb} ${providerName}`} />
      <SignedInBar
        signedInAs={props.signedInAs}
        returnTo={props.signOutReturn}
      />
      <h1 className="text-2xl font-semibold">
        {verb} {providerName} to {orgName}
      </h1>
      <dl className="grid grid-cols-[auto_1fr] gap-x-2 text-sm">
        <dt className="text-muted-foreground">For:</dt>
        <dd>{owner === "org" ? "the whole organization" : "you"}</dd>
        {props.using && (
          <>
            <dt className="text-muted-foreground">Using:</dt>
            <dd>
              {props.using === "org"
                ? `${orgName}'s own ${providerName} app`
                : `Habitat's ${providerName} app`}
            </dd>
          </>
        )}
        {props.loginHost && (
          <>
            <dt className="text-muted-foreground">Signing in at:</dt>
            <dd className="break-all">{props.loginHost}</dd>
          </>
        )}
      </dl>
      <form onSubmit={onSubmit}>
        <fieldset disabled={form.processing} className="flex flex-col gap-4">
          {!reconnect && (
            <Field>
              <FieldLabel htmlFor="connection-name">Name</FieldLabel>
              <Input
                id="connection-name"
                name="name"
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
            </Field>
          )}
          {kind === "form" &&
            fields.map((f) => (
              <Field key={f.name}>
                <FieldLabel htmlFor={`field-${f.name}`}>{f.label}</FieldLabel>
                <Input
                  id={`field-${f.name}`}
                  name={f.name}
                  type={f.secret ? "password" : "text"}
                  autoComplete="off"
                  required={!f.optional}
                  value={values[f.name] ?? ""}
                  onChange={(e) =>
                    setValues((v) => ({ ...v, [f.name]: e.target.value }))
                  }
                />
              </Field>
            ))}
          {shareable && (
            <div className="flex items-start gap-2 text-sm">
              <input
                type="checkbox"
                id="shared"
                className="mt-1"
                checked={shared}
                onChange={(e) => setShared(e.target.checked)}
              />
              <label htmlFor="shared">
                Let {orgName}'s connectors read with this account
              </label>
            </div>
          )}
          {error && (
            <p role="alert" className="text-sm text-destructive">
              {error.message}
            </p>
          )}
          <Button type="submit">
            {kind === "redirect" ? `Continue to ${providerName}` : verb}
          </Button>
        </fieldset>
      </form>
      <div className="flex items-center justify-between gap-2 text-sm">
        <a href={props.cancel} className="underline">
          Cancel
        </a>
        {props.returnHost && (
          <span className="text-muted-foreground">
            You will return to {props.returnHost}
          </span>
        )}
      </div>
    </div>
  );
}
