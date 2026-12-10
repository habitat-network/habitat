import { useQuery } from "@tanstack/react-query";
import { createFileRoute, Link, useNavigate } from "@tanstack/react-router";
import {
  Button,
  Field,
  FieldDescription,
  FieldLabel,
  Input,
  toast,
} from "internal/components/ui";
import { ArrowLeft } from "lucide-react";
import { useState } from "react";
import { PermissionSetEditor } from "@/components/identities/PermissionSetEditor";
import { PageBody, PageHeader } from "@/components/shell/PageHeader";
import {
  createAgentIdentity,
  emptySources,
  type PermissionSet,
} from "@/lib/agentIdentities";
import { myGroupProfileQuery } from "@/lib/queries/groups";

// New agent identity (demo): a name and a permission set that scopes what
// an agent signed in with it can do, down from the member's own access.

export const Route = createFileRoute("/_member/g/$org/identities/new")({
  component: NewIdentityPage,
});

function NewIdentityPage() {
  const { org } = Route.useParams();
  const { member } = Route.useRouteContext();
  const navigate = useNavigate();
  const { data: profile } = useQuery(myGroupProfileQuery({ org }));
  const actingFor = profile?.displayName || member.handle || "you";

  const [name, setName] = useState("");
  const [permissions, setPermissions] = useState<PermissionSet>({
    mode: "custom",
    sources: emptySources(),
  });

  const create = () => {
    const identity = createAgentIdentity({
      name: name.trim(),
      actingFor,
      permissions,
    });
    toast.add({
      type: "success",
      title: "Identity created",
      description: `Choose "${identity.name}" when you connect an agent to Habitat.`,
    });
    void navigate({ to: "/g/$org/identities", params: { org } });
  };

  return (
    <>
      <PageHeader title="New agent identity">
        <Button
          variant="ghost"
          render={<Link to="/g/$org/identities" params={{ org }} />}
        >
          <ArrowLeft data-icon="inline-start" />
          Agent identities
        </Button>
      </PageHeader>
      <PageBody>
        <form
          className="flex flex-col gap-6"
          onSubmit={(e) => {
            e.preventDefault();
            create();
          }}
        >
          <Field className="max-w-md">
            <FieldLabel htmlFor="identity-name">Name</FieldLabel>
            <Input
              id="identity-name"
              placeholder={`${actingFor}'s Sales Agent`}
              value={name}
              onChange={(e) => setName(e.target.value)}
              autoFocus
            />
            <FieldDescription>
              Acting for {actingFor}. Agents signed in with this identity show
              up under this name in the audit log.
            </FieldDescription>
          </Field>
          <section className="flex flex-col gap-3">
            <h2 className="text-sm font-semibold">Permission set</h2>
            <PermissionSetEditor
              value={permissions}
              onChange={setPermissions}
              actingFor={actingFor}
            />
          </section>
          <div className="flex justify-end gap-2">
            <Button
              type="button"
              variant="outline"
              render={<Link to="/g/$org/identities" params={{ org }} />}
            >
              Cancel
            </Button>
            <Button type="submit" disabled={!name.trim()}>
              Create identity
            </Button>
          </div>
        </form>
      </PageBody>
    </>
  );
}
