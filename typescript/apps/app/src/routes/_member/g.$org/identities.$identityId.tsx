import { createFileRoute, Link, useNavigate } from "@tanstack/react-router";
import { Button, toast } from "internal/components/ui";
import { ArrowLeft } from "lucide-react";
import { useState } from "react";
import { PermissionSetEditor } from "@/components/identities/PermissionSetEditor";
import { PageBody, PageHeader } from "@/components/shell/PageHeader";
import {
  type AgentIdentity,
  type PermissionSet,
  revokeAgentIdentity,
  timeAgo,
  updateAgentIdentity,
  useAgentIdentity,
} from "@/lib/agentIdentities";

// One agent identity (demo, wireframe 3B-1): who it acts for, where it has
// signed in from, and its permission set, which can be edited or revoked.

export const Route = createFileRoute("/_member/g/$org/identities/$identityId")(
  { component: IdentityPage },
);

function IdentityPage() {
  const { org, identityId } = Route.useParams();
  const identity = useAgentIdentity(identityId);
  return (
    <>
      <PageHeader title={identity?.name ?? "Agent identity"}>
        <Button
          variant="ghost"
          render={<Link to="/g/$org/identities" params={{ org }} />}
        >
          <ArrowLeft data-icon="inline-start" />
          Agent identities
        </Button>
      </PageHeader>
      <PageBody>
        {identity ? (
          // Keyed so the form starts over when another identity is opened.
          <IdentityEditor key={identity.id} identity={identity} />
        ) : (
          <p className="text-sm text-muted-foreground">
            This identity doesn't exist or was revoked.
          </p>
        )}
      </PageBody>
    </>
  );
}

function IdentityEditor({ identity }: { identity: AgentIdentity }) {
  const { org } = Route.useParams();
  const navigate = useNavigate();
  const [permissions, setPermissions] = useState<PermissionSet>(
    identity.permissions,
  );
  const dirty =
    JSON.stringify(permissions) !== JSON.stringify(identity.permissions);

  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-wrap items-end gap-2">
        <dl className="flex flex-1 flex-wrap gap-8 text-sm">
          <Meta label="Acting for">{identity.actingFor}</Meta>
          <Meta label="Signed in from">
            {identity.signedInFrom.length > 0
              ? `${identity.signedInFrom.join(", ")} · ${formatDate(identity.createdAt)}`
              : "Not signed in yet"}
          </Meta>
          <Meta label="Last used">
            {identity.lastUsedAt === null ? (
              "Never"
            ) : (
              <>
                {timeAgo(identity.lastUsedAt)} ·{" "}
                <Link
                  to="/g/$org/activity"
                  params={{ org }}
                  className="underline underline-offset-2"
                >
                  see audit log
                </Link>
              </>
            )}
          </Meta>
        </dl>
        <Button
          variant="outline"
          onClick={() => {
            revokeAgentIdentity(identity.id);
            toast.add({ type: "success", title: `Revoked ${identity.name}` });
            void navigate({ to: "/g/$org/identities", params: { org } });
          }}
        >
          Revoke
        </Button>
        <Button
          disabled={!dirty}
          onClick={() => {
            updateAgentIdentity(identity.id, { permissions });
            toast.add({ type: "success", title: "Permission set saved" });
          }}
        >
          Save
        </Button>
      </div>
      <section className="flex flex-col gap-3">
        <h3 className="text-sm font-semibold">Permission set</h3>
        <PermissionSetEditor
          value={permissions}
          onChange={setPermissions}
          actingFor={identity.actingFor}
        />
      </section>
    </div>
  );
}

function Meta({
  label,
  children,
}: {
  label: string;
  children: React.ReactNode;
}) {
  return (
    <div className="flex flex-col gap-0.5">
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd>{children}</dd>
    </div>
  );
}

function formatDate(ms: number) {
  return new Date(ms).toLocaleDateString(undefined, {
    month: "short",
    day: "numeric",
  });
}
