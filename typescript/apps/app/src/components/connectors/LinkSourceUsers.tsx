import { useSuspenseQuery } from "@tanstack/react-query";
import {
  Button,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "internal/components/ui";
import { useState } from "react";
import { membersQuery } from "@/lib/queries/members";

export interface SourceUser {
  id: string;
  name: string;
  email: string;
}

// LinkChanges is who users of the source are from now on, by user ID. null is
// for one who is linked to nobody any more.
export type LinkChanges = Record<string, string | null>;

// LinkSourceUsers maps a source's users to members by hand. A connector that
// matches by email (Slack) links users whose email a member verified on its
// own sync; those links show here and can be changed like any other. Only the
// rows the admin changed are saved, as others may have changed the rest.
export function LinkSourceUsers({
  org,
  users,
  error,
  identities,
  saving,
  onSave,
}: {
  org: string;
  users: SourceUser[];
  error: string | null;
  identities: Record<string, string>;
  saving: boolean;
  onSave: (changes: LinkChanges, onSaved: () => void) => void;
}) {
  const { data: members } = useSuspenseQuery(membersQuery({ org }));
  // What the admin chose and hasn't saved. "" is nobody.
  const [drafts, setDrafts] = useState<Record<string, string>>({});
  // What was saved, over what the list said then. The service answers before a
  // link is made, so the saved one shows until the list says something else.
  const [saved, setSaved] = useState<
    Record<string, { over: string; did: string }>
  >({});
  const listedAs = (id: string) => identities[id] ?? "";
  const linkOf = (id: string) => {
    const save = saved[id];
    return save?.over === listedAs(id) ? save.did : listedAs(id);
  };
  // Forgets a saved link for good once the list says something else, even if
  // the list goes back to what it said before.
  const [seen, setSeen] = useState(identities);
  if (seen !== identities) {
    setSeen(identities);
    setSaved(pick(saved, (id, { over }) => over === listedAs(id)));
  }
  const changed = pick(drafts, (id, did) => did !== linkOf(id));

  const save = () =>
    onSave(
      mapValues(changed, (did) => did || null),
      () => {
        setSaved((s) => ({
          ...s,
          ...mapValues(changed, (did, id) => ({ over: listedAs(id), did })),
        }));
        // One chosen while the save was under way stays.
        setDrafts((d) => pick(d, (id, did) => changed[id] !== did));
      },
    );

  return (
    <div className="flex flex-col gap-2">
      <h3 className="font-medium">Source users</h3>
      <p className="text-muted-foreground text-sm">
        Link each source user to a member. A linked member reads what the source
        lets that user read.
      </p>
      {error ? (
        <p className="text-destructive text-sm">{error}</p>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Source user</TableHead>
              <TableHead>Email</TableHead>
              <TableHead>Member</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {users.map((u) => (
              <TableRow key={u.id}>
                <TableCell>{u.name}</TableCell>
                <TableCell>{u.email}</TableCell>
                <TableCell>
                  <select
                    aria-label={`Member for ${u.name}`}
                    className="border-input bg-background h-8 rounded-md border px-2 text-sm"
                    value={drafts[u.id] ?? linkOf(u.id)}
                    onChange={(e) => {
                      const did = e.target.value;
                      const { [u.id]: _, ...others } = drafts;
                      setDrafts(
                        did === linkOf(u.id)
                          ? others
                          : { ...others, [u.id]: did },
                      );
                    }}
                  >
                    <option value="">Not linked</option>
                    {members.map((m) => (
                      <option key={m.did} value={m.did}>
                        {m.handle ?? m.did}
                      </option>
                    ))}
                  </select>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      <div>
        <Button
          onClick={save}
          // Nobody can check links to users that the page doesn't show.
          disabled={
            saving || error !== null || Object.keys(changed).length === 0
          }
        >
          Save links
        </Button>
      </div>
    </div>
  );
}

const pick = <T,>(
  record: Record<string, T>,
  isKept: (key: string, value: T) => boolean,
) =>
  Object.fromEntries(
    Object.entries(record).filter(([key, value]) => isKept(key, value)),
  );

const mapValues = <T, U>(
  record: Record<string, T>,
  f: (value: T, key: string) => U,
) =>
  Object.fromEntries(
    Object.entries(record).map(([key, value]) => [key, f(value, key)]),
  );
