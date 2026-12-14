import { createFileRoute } from "@tanstack/react-router";
import { Spaces } from "@/components/explorer/Explorer";

// The group's spaces of one type: at:space/<org>/<type>.
export const Route = createFileRoute("/_member/g/$org/explorer/$spaceType/")({
  component: function SpacesPage() {
    const { org, spaceType } = Route.useParams();
    return <Spaces org={org} spaceType={spaceType} />;
  },
});
