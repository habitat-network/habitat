import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarHeader,
  SidebarInset,
  SidebarMenu,
  SidebarMenuItem,
  SidebarProvider,
  Skeleton,
} from "internal/components/ui";

// PageSkeleton stands in for a page while its route data loads: a header
// bar and a few content rows, matching PageHeader / PageBody.
export function PageSkeleton() {
  return (
    <div aria-busy="true" aria-label="Loading">
      <div className="flex min-h-14 items-center gap-3 border-b px-4 py-2">
        <Skeleton className="size-7" />
        <Skeleton className="h-5 w-40" />
      </div>
      <div className="mx-auto w-full max-w-5xl space-y-3 p-6">
        <Skeleton className="h-8 w-56" />
        {Array.from({ length: 6 }, (_, i) => (
          <Skeleton key={i} className="h-12 w-full" />
        ))}
      </div>
    </div>
  );
}

// Fixed widths: the skeleton is rendered on the server and hydrated, so it
// can't be random (SidebarMenuSkeleton is).
const NAV_WIDTHS = ["55%", "70%", "60%", "75%"];

function NavRowSkeleton({ width }: { width: string }) {
  return (
    <SidebarMenuItem>
      <div className="flex h-8 items-center gap-2 px-2">
        <Skeleton className="size-4 rounded-md" />
        <Skeleton className="h-4" style={{ width }} />
      </div>
    </SidebarMenuItem>
  );
}

// ShellSkeleton is the whole signed-in layout (sidebar and page) shown
// instantly on first load, while the session, memberships and groups are
// still being fetched.
export function ShellSkeleton() {
  return (
    <SidebarProvider>
      <Sidebar variant="inset">
        <SidebarHeader>
          <Skeleton className="h-10 w-full" />
        </SidebarHeader>
        <SidebarContent>
          <SidebarGroup>
            <SidebarMenu>
              {NAV_WIDTHS.map((w) => (
                <NavRowSkeleton key={w} width={w} />
              ))}
            </SidebarMenu>
          </SidebarGroup>
          <SidebarGroup>
            <SidebarMenu>
              {NAV_WIDTHS.map((w) => (
                <NavRowSkeleton key={w} width={w} />
              ))}
            </SidebarMenu>
          </SidebarGroup>
        </SidebarContent>
        <SidebarFooter>
          <Skeleton className="h-10 w-full" />
        </SidebarFooter>
      </Sidebar>
      <SidebarInset className="min-h-svh">
        <PageSkeleton />
      </SidebarInset>
    </SidebarProvider>
  );
}
