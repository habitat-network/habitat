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

// LinkSourceUsers maps a source's users to members by hand. A connector that
// matches by email (Slack) links users whose email a member verified on its
// own sync; those links show here and can be changed like any other.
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
  onSave: (links: Record<string, string>) => void;
}) {
  const { data: members } = useSuspenseQuery(membersQuery({ org }));
  const [links, setLinks] = useState<Record<string, string>>(identities);
  return (
    <div className="flex flex-col gap-2">
      <h3 className="font-medium">Source users</h3>
      <p className="text-muted-foreground text-sm">
        Link each source user to a member. A linked member reads the channels
        the source lets that user read.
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
                    value={links[u.id] ?? ""}
                    onChange={(e) =>
                      setLinks((l) => ({ ...l, [u.id]: e.target.value }))
                    }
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
          onClick={() =>
            onSave(
              Object.fromEntries(
                Object.entries(links).filter(([, did]) => did !== ""),
              ),
            )
          }
          disabled={saving}
        >
          Save links
        </Button>
      </div>
    </div>
  );
}
