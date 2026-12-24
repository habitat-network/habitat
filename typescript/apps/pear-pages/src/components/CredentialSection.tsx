import { useForm } from "@inertiajs/react";
import {
  Badge,
  Button,
  Field,
  FieldLabel,
  Input,
} from "internal/components/ui";
import { KeyRound } from "lucide-react";
import { type FormEvent, useState } from "react";
import {
  actionSummary,
  type CredentialEntry,
  type CredentialError,
  connectionLabel,
  providerLabel,
} from "./credentials";

// CredentialSection is the consent page's "Connected accounts": one row per
// credential scope the app asked for, with the member's connections to
// narrow, or a way to connect one in place.
export function CredentialSection({
  request,
  entries,
  ticked,
  onTick,
  error,
}: {
  request: string;
  entries: CredentialEntry[];
  // ticked is the member's chosen connection IDs per provider; a provider
  // not in it has every connection ticked.
  ticked: Record<string, string[]>;
  onTick: (provider: string, ids: string[]) => void;
  error?: CredentialError;
}) {
  if (!entries.length) return null;
  return (
    <section className="flex flex-col gap-2">
      <h2 className="px-4 text-sm font-medium">Connected accounts</h2>
      <ul className="flex flex-col gap-3">
        {entries.map((entry) => (
          <li key={entry.scope} className="flex items-start gap-3 px-4 text-sm">
            <KeyRound
              className="mt-0.5 size-5 shrink-0 text-muted-foreground"
              aria-hidden
            />
            <div className="flex min-w-0 flex-1 flex-col gap-1">
              <span className="font-medium break-words">
                {providerLabel(entry)}
              </span>
              <span className="text-xs text-muted-foreground">
                {actionSummary(entry.actions)}
              </span>
              <EntryBody
                request={request}
                entry={entry}
                ticked={ticked[entry.provider]}
                onTick={onTick}
              />
              {error?.provider === entry.provider && (
                <p role="alert" className="text-xs text-destructive">
                  {error.message}
                </p>
              )}
            </div>
          </li>
        ))}
      </ul>
    </section>
  );
}

function EntryBody({
  request,
  entry,
  ticked,
  onTick,
}: {
  request: string;
  entry: CredentialEntry;
  ticked: string[] | undefined;
  onTick: (provider: string, ids: string[]) => void;
}) {
  switch (entry.state) {
    case "ready":
      if (entry.membersShare) {
        // Members' own accounts serve the app; a manager may still connect
        // the org's, in place when it has none yet.
        const orgHasNone = entry.connections.length === 0;
        return (
          <>
            <span className="text-xs">
              Members' own accounts, as each member shares theirs with the
              organization
              {!orgHasNone &&
                `, and ${entry.connections.map(connectionLabel).join(", ")}`}
            </span>
            {entry.connect &&
              (orgHasNone ? (
                <ConnectForm request={request} entry={entry} />
              ) : (
                <ConnectAnother request={request} entry={entry} />
              ))}
          </>
        );
      }
      return (
        <>
          <Connections entry={entry} ticked={ticked} onTick={onTick} />
          {entry.connect && <ConnectAnother request={request} entry={entry} />}
        </>
      );
    case "needsSetup":
      return (
        <>
          <span className="text-xs text-muted-foreground">Not set up yet.</span>
          <ConnectForm request={request} entry={entry} />
        </>
      );
    case "needsManager":
      return (
        <NotGranted
          text={
            entry.note ??
            `Not set up yet. Ask someone who manages ${providerLabel(entry)}.`
          }
        />
      );
    case "unavailable":
      return <NotGranted text={entry.note ?? "Your roles can't grant this."} />;
  }
}

function NotGranted({ text }: { text: string }) {
  return (
    <div className="flex flex-wrap items-center gap-2">
      <span className="text-xs text-muted-foreground">{text}</span>
      <Badge variant="outline">Not granted</Badge>
    </div>
  );
}

function Connections({
  entry,
  ticked,
  onTick,
}: {
  entry: CredentialEntry;
  ticked: string[] | undefined;
  onTick: (provider: string, ids: string[]) => void;
}) {
  const [only] = entry.connections;
  if (entry.connections.length === 1 && only) {
    return <span className="text-xs">{connectionLabel(only)}</span>;
  }
  const current = ticked ?? entry.connections.map((c) => c.id);
  return (
    <ul className="flex flex-col gap-1">
      {entry.connections.map((c) => {
        const id = `credential-${entry.provider}-${c.id}`;
        return (
          <li key={c.id} className="flex items-center gap-2 text-xs">
            <input
              type="checkbox"
              id={id}
              checked={current.includes(c.id)}
              onChange={(e) =>
                onTick(
                  entry.provider,
                  e.target.checked
                    ? entry.connections
                        .map((x) => x.id)
                        .filter((x) => x === c.id || current.includes(x))
                    : current.filter((x) => x !== c.id),
                )
              }
            />
            <label htmlFor={id}>{connectionLabel(c)}</label>
          </li>
        );
      })}
    </ul>
  );
}

// ConnectAnother offers a member who manages a ready provider another
// connection: a redirect provider connects at once, a form provider first
// shows its fields.
function ConnectAnother({
  request,
  entry,
}: {
  request: string;
  entry: CredentialEntry;
}) {
  const [open, setOpen] = useState(false);
  if (entry.connect?.kind !== "form") {
    return (
      <ConnectForm request={request} entry={entry} label="Connect another" />
    );
  }
  if (open) return <ConnectForm request={request} entry={entry} />;
  return (
    <Button
      type="button"
      variant="outline"
      size="sm"
      className="self-start"
      onClick={() => setOpen(true)}
    >
      Connect another
    </Button>
  );
}

// ConnectForm connects a credential in place: a form provider posts the
// typed values, a redirect provider just posts and pear answers with the
// provider's authorization page as a full page visit.
function ConnectForm({
  request,
  entry,
  label = "Connect",
}: {
  request: string;
  entry: CredentialEntry;
  label?: string;
}) {
  const fields =
    entry.connect?.kind === "form" ? (entry.connect.fields ?? []) : [];
  const [values, setValues] = useState<Record<string, string>>({});
  const form = useForm({});
  form.transform(() => ({ request, provider: entry.provider, values }));
  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    form.post("/oauth/consent/credential");
  };
  return (
    <form onSubmit={onSubmit} className="flex flex-col gap-2">
      {fields.map((f) => {
        const id = `credential-${entry.provider}-${f.name}`;
        return (
          <Field key={f.name}>
            <FieldLabel htmlFor={id}>{f.label}</FieldLabel>
            <Input
              id={id}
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
        );
      })}
      <Button
        type="submit"
        variant="outline"
        size="sm"
        className="self-start"
        disabled={form.processing}
      >
        {label}
      </Button>
    </form>
  );
}
