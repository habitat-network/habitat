import { createFileRoute } from "@tanstack/react-router";
import { SpaceView } from "@/components/explorer/Explorer";
import { spaceOf } from "@/lib/explorerUri";

// One space's writers: at:space/<org>/<type>/<skey>.
export const Route = createFileRoute(
  "/_member/g/$org/explorer/$spaceType/$skey/",
)({
  component: function SpacePage() {
    const { org, spaceType, skey } = Route.useParams();
    const path = { did: org, spaceType, skey };
    return <SpaceView org={org} path={path} space={spaceOf(path)!} />;
  },
});
