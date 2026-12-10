import { createFileRoute } from "@tanstack/react-router";
import { Collections } from "@/components/explorer/Explorer";
import { spaceOf } from "@/lib/explorerUri";

// The collections a writer has records in: .../<skey>/<repo>.
export const Route = createFileRoute(
  "/_member/g/$org/explorer/$spaceType/$skey/$repo/",
)({
  component: function CollectionsPage() {
    const { org, spaceType, skey, repo } = Route.useParams();
    const path = { did: org, spaceType, skey, repo };
    return (
      <Collections org={org} path={path} space={spaceOf(path)!} repo={repo} />
    );
  },
});
