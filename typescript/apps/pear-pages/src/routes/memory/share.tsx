import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";
import { pageTitle } from "@/components/Brand";
import { MemorySharePage } from "@/components/MemoryShare";
import { fetchShare, type ShareLoad } from "@/lib/memoryShare";
import { requireSession } from "@/lib/session";

// Where the creator of a staged memory chooses who can see it. MCP clients
// open it through URL elicitation.
export const Route = createFileRoute("/memory/share")({
  head: () => pageTitle("Save memory"),
  // A missing id is shown as an expired link, not an error.
  validateSearch: z.object({ id: z.string().catch("") }),
  loaderDeps: ({ search }) => ({ id: search.id }),
  loader: async ({ deps }): Promise<ShareLoad> => {
    if (!deps.id) return { kind: "expired" };
    await requireSession();
    return fetchShare(deps.id);
  },
  component: SharePage,
});

function SharePage() {
  const { id } = Route.useSearch();
  const load = Route.useLoaderData();
  return <MemorySharePage id={id} load={load} />;
}
