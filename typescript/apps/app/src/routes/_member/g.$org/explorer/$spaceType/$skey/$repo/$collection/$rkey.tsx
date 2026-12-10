import { createFileRoute } from "@tanstack/react-router";
import { RecordView } from "@/components/explorer/Explorer";
import { spaceOf } from "@/lib/explorerUri";

// One record: .../<collection>/<rkey>.
export const Route = createFileRoute(
  "/_member/g/$org/explorer/$spaceType/$skey/$repo/$collection/$rkey",
)({
  component: function RecordPage() {
    const { org, spaceType, skey, repo, collection, rkey } = Route.useParams();
    const path = { did: org, spaceType, skey, repo, collection };
    return (
      <RecordView
        org={org}
        space={spaceOf(path)!}
        repo={repo}
        collection={collection}
        rkey={rkey}
      />
    );
  },
});
