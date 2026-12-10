import { useMemo, useState, type ReactNode } from "react";
import { useMutation } from "@tanstack/react-query";
import { X } from "lucide-react";
import {
  Badge,
  Button,
  Card,
  CardContent,
  Field,
  FieldDescription,
  FieldError,
  FieldLabel,
  FieldLegend,
  FieldSet,
  Input,
  RadioGroup,
  RadioGroupItem,
} from "internal/components/ui";
import {
  cancelShare,
  commitShare,
  fetchShare,
  type Audience,
  type ShareLoad,
  type ShareMember,
} from "@/lib/memoryShare";
import { signInUrl } from "@/lib/session";

type Choice = "everyone" | "private" | "members";

const SAVED = "Saved. You can close this tab and return to your assistant.";
const EXPIRED =
  "This link has expired; ask your assistant to save the memory again.";

function Message({ children }: { children: ReactNode }) {
  return (
    <div className="flex w-full max-w-md flex-col gap-4" role="status">
      <p className="text-sm">{children}</p>
    </div>
  );
}

const label = (m: ShareMember) => m.displayName || m.handle;

// MemorySharePage is where a memory's creator picks who can see it. load is
// the stage as the route loader read it.
export function MemorySharePage({ id, load }: { id: string; load: ShareLoad }) {
  const [state, setState] = useState<ShareLoad | "cancelled">(load);
  if (state === "cancelled")
    return <Message>Cancelled. Nothing was saved.</Message>;
  switch (state.kind) {
    case "expired":
      return <Message>{EXPIRED}</Message>;
    case "forbidden":
      return <Message>This memory belongs to someone else.</Message>;
    case "committed":
      return <Message>{SAVED}</Message>;
    case "pending":
      return <Chooser id={id} load={state} onState={setState} />;
  }
}

function Chooser({
  id,
  load,
  onState,
}: {
  id: string;
  load: Extract<ShareLoad, { kind: "pending" }>;
  onState: (s: ShareLoad | "cancelled") => void;
}) {
  const { draft, org, members } = load;
  const [choice, setChoice] = useState<Choice>("everyone");
  const [picked, setPicked] = useState<ShareMember[]>([]);
  const [query, setQuery] = useState("");
  const [notice, setNotice] = useState("");

  const matches = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return [];
    return members
      .filter((m) => !picked.some((p) => p.did === m.did))
      .filter(
        (m) =>
          m.handle.toLowerCase().includes(q) ||
          (m.displayName ?? "").toLowerCase().includes(q),
      )
      .slice(0, 8);
  }, [query, members, picked]);

  const save = useMutation({
    mutationFn: async (audience: Audience) => {
      const result = await commitShare(id, audience);
      switch (result.kind) {
        case "saved":
          onState({ kind: "committed", org });
          return;
        case "conflict":
          setNotice("Already saving…");
          onState(await fetchShare(id));
          return;
        case "expired":
        case "forbidden":
          onState({ kind: result.kind });
          return;
        case "unauthorized":
          window.location.href = signInUrl(location.pathname + location.search);
          return;
        case "invalid":
          setNotice("Someone you picked isn't a member of this organization.");
          return;
      }
    },
  });
  const cancel = useMutation({
    mutationFn: async () => {
      await cancelShare(id);
      onState("cancelled");
    },
  });

  const busy = save.isPending || cancel.isPending;
  const canSave = choice !== "members" || picked.length > 0;
  const audience = (): Audience =>
    choice === "members"
      ? { kind: "members", members: picked.map((m) => m.did) }
      : { kind: choice };
  const error = save.error ?? cancel.error;

  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <h1 className="text-2xl font-semibold">Save memory</h1>
      <Card>
        <CardContent className="flex flex-col gap-2">
          {draft.title && <p className="font-medium">{draft.title}</p>}
          <p className="text-sm whitespace-pre-wrap text-muted-foreground">
            {draft.content}
          </p>
        </CardContent>
      </Card>

      <FieldSet className="gap-3">
        <FieldLegend variant="label">Who can see it?</FieldLegend>
        <RadioGroup
          value={choice}
          onValueChange={(v) => setChoice(v as Choice)}
        >
          <Field orientation="horizontal">
            <RadioGroupItem value="everyone" id="aud-everyone" />
            <FieldLabel htmlFor="aud-everyone">
              Everyone in {org.name}
            </FieldLabel>
          </Field>
          <Field orientation="horizontal">
            <RadioGroupItem value="private" id="aud-private" />
            <FieldLabel htmlFor="aud-private">Private</FieldLabel>
          </Field>
          <Field orientation="horizontal">
            <RadioGroupItem value="members" id="aud-members" />
            <FieldLabel htmlFor="aud-members">Specific people</FieldLabel>
          </Field>
        </RadioGroup>
      </FieldSet>

      {choice === "members" && (
        <div className="flex flex-col gap-2 pl-6">
          <Input
            placeholder="Search people"
            aria-label="Search people"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
          {matches.length > 0 && (
            <ul className="flex flex-col rounded-lg border bg-card">
              {matches.map((m) => (
                <li key={m.did}>
                  <button
                    type="button"
                    className="flex w-full flex-col px-3 py-2 text-left text-sm hover:bg-muted"
                    onClick={() => {
                      setPicked([...picked, m]);
                      setQuery("");
                    }}
                  >
                    <span>{label(m)}</span>
                    {m.displayName && (
                      <span className="text-xs text-muted-foreground">
                        {m.handle}
                      </span>
                    )}
                  </button>
                </li>
              ))}
            </ul>
          )}
          {picked.length > 0 ? (
            <div className="flex flex-wrap gap-1">
              {picked.map((m) => (
                <Badge key={m.did} variant="secondary" className="gap-1">
                  {label(m)}
                  <button
                    type="button"
                    aria-label={`Remove ${label(m)}`}
                    onClick={() =>
                      setPicked(picked.filter((p) => p.did !== m.did))
                    }
                  >
                    <X className="size-3" aria-hidden />
                  </button>
                </Badge>
              ))}
            </div>
          ) : (
            <FieldDescription>Pick at least one person.</FieldDescription>
          )}
        </div>
      )}

      {notice && <p className="text-sm text-destructive">{notice}</p>}
      {error && (
        <FieldError>Something went wrong. Please try again.</FieldError>
      )}

      <div className="flex justify-end gap-2">
        <Button
          type="button"
          variant="secondary"
          disabled={busy}
          onClick={() => cancel.mutate()}
        >
          Cancel
        </Button>
        <Button
          type="button"
          disabled={busy || !canSave}
          onClick={() => {
            setNotice("");
            save.mutate(audience());
          }}
        >
          Save memory
        </Button>
      </div>
    </div>
  );
}
