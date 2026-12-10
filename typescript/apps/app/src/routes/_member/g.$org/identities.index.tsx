import { createFileRoute, Link, useNavigate } from "@tanstack/react-router";
import {
  Badge,
  Button,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "internal/components/ui";
import { Fingerprint, Plus } from "lucide-react";
import {
  EmptyState,
  PageBody,
  PageHeader,
} from "@/components/shell/PageHeader";
import {
  summarizePermissions,
  timeAgo,
  useAgentIdentities,
} from "@/lib/agentIdentities";

// Agent identities (demo, wireframe 3A): the identities people sign agents
// and apps in with. By default one has its person's full access; a scoped
// one is limited to a permission set. Mock data, see lib/agentIdentities.

export const Route = createFileRoute("/_member/g/$org/identities/")({
  component: IdentitiesPage,
});

function IdentitiesPage() {
  const { org } = Route.useParams();
  const navigate = useNavigate();
  const identities = useAgentIdentities();

  return (
    <>
      <PageHeader
        title="Agent identities"
        description="Identities people use to sign in agents and apps"
      >
        <Button render={<Link to="/g/$org/identities/new" params={{ org }} />}>
          <Plus data-icon="inline-start" />
          New identity
        </Button>
      </PageHeader>
      <PageBody>
        {identities.length === 0 ? (
          <EmptyState icon={<Fingerprint />} title="No agent identities yet">
            Create one to give an agent a scoped-down version of your access.
          </EmptyState>
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Identity</TableHead>
                <TableHead>Acting for</TableHead>
                <TableHead>Signed in from</TableHead>
                <TableHead>Permission set</TableHead>
                <TableHead>Last used</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {identities.map((identity) => {
                const scoped = identity.permissions.mode !== "full";
                return (
                  <TableRow
                    key={identity.id}
                    className="cursor-pointer"
                    onClick={() =>
                      navigate({
                        to: "/g/$org/identities/$identityId",
                        params: { org, identityId: identity.id },
                      })
                    }
                  >
                    <TableCell>
                      <Link
                        to="/g/$org/identities/$identityId"
                        params={{ org, identityId: identity.id }}
                        className="font-medium hover:underline"
                        onClick={(e) => e.stopPropagation()}
                      >
                        {identity.name}
                      </Link>
                    </TableCell>
                    <TableCell>{identity.actingFor}</TableCell>
                    <TableCell className="text-muted-foreground">
                      {identity.signedInFrom.length > 0
                        ? identity.signedInFrom.join(", ")
                        : "Not signed in yet"}
                    </TableCell>
                    <TableCell className="max-w-sm whitespace-normal">
                      {scoped ? (
                        <span className="flex items-start gap-2">
                          <Badge variant="outline" className="shrink-0">
                            Scoped
                          </Badge>
                          <span>
                            {summarizePermissions(identity.permissions)}
                          </span>
                        </span>
                      ) : (
                        <span className="text-muted-foreground">
                          Full access
                        </span>
                      )}
                    </TableCell>
                    <TableCell className="text-muted-foreground">
                      {timeAgo(identity.lastUsedAt)}
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        )}
      </PageBody>
    </>
  );
}
