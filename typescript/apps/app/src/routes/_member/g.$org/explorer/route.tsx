import { createFileRoute, Outlet, useParams } from "@tanstack/react-router";
import { Badge } from "internal/components/ui";
import { Crumbs, JumpBar } from "@/components/explorer/Explorer";
import { PageBody, PageHeader } from "@/components/shell/PageHeader";
import { formatExplorerUri, type ExplorerPath } from "@/lib/explorerUri";

// The records explorer (dev only, see AppSidebar): the group's spaces and
// records, read straight from com.atproto.space.* as the signed-in member,
// so it shows only what they may read. Each segment of a space URI is a
// route of its own under this layout:
//
//   explorer                                         the group's space types
//   explorer/$spaceType                              the spaces of that type
//   explorer/$spaceType/$skey                        one space's writers
//   .../$skey/$repo                                  a writer's collections
//   .../$repo/$collection                            its records there
//   .../$collection/$rkey                            one record
//
// The layout holds what every level shares: the address bar, which takes a
// partial space URI and goes to its level, and the breadcrumbs.

export const Route = createFileRoute("/_member/g/$org/explorer")({
  component: ExplorerLayout,
});

function ExplorerLayout() {
  // The deepest level's params, whichever level is showing.
  const params = useParams({ strict: false });
  const org = params.org ?? "";
  const path: ExplorerPath = {
    did: org,
    spaceType: params.spaceType,
    skey: params.skey,
    repo: params.repo,
    collection: params.collection,
    rkey: params.rkey,
  };
  return (
    <>
      <PageHeader
        title={
          <span className="flex items-center gap-2">
            Records explorer <Badge variant="secondary">Dev</Badge>
          </span>
        }
        description="The group's spaces and records you can read, from com.atproto.space"
      />
      <PageBody className="flex flex-col gap-4">
        <JumpBar key={formatExplorerUri(path)} org={org} current={path} />
        <Crumbs org={org} path={path} />
        <Outlet />
      </PageBody>
    </>
  );
}
