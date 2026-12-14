import { createFileRoute } from "@tanstack/react-router";
import { Records } from "@/components/explorer/Explorer";
import { spaceOf } from "@/lib/explorerUri";

// A writer's records in one collection: .../<repo>/<collection>.
export const Route = createFileRoute(
  "/_member/g/$org/explorer/$spaceType/$skey/$repo/$collection/",
)({
  component: function RecordsPage() {
    const { org, spaceType, skey, repo, collection } = Route.useParams();
    const path = { did: org, spaceType, skey, repo, collection };
    return (
      <Records
        org={org}
        path={path}
        space={spaceOf(path)!}
        repo={repo}
        collection={collection}
      />
    );
  },
});
