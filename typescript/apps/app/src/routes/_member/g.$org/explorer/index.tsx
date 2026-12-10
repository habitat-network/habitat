import { createFileRoute } from "@tanstack/react-router";
import { SpaceTypes } from "@/components/explorer/Explorer";

// The group's space types: at:space/<org>.
export const Route = createFileRoute("/_member/g/$org/explorer/")({
  component: function SpaceTypesPage() {
    const { org } = Route.useParams();
    return <SpaceTypes org={org} />;
  },
});
