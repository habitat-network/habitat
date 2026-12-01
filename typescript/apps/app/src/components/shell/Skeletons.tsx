import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarHeader,
  SidebarInset,
  SidebarMenu,
  SidebarMenuItem,
  SidebarMenuSkeleton,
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
              {Array.from({ length: 4 }, (_, i) => (
                <SidebarMenuItem key={i}>
                  <SidebarMenuSkeleton showIcon />
                </SidebarMenuItem>
              ))}
            </SidebarMenu>
          </SidebarGroup>
          <SidebarGroup>
            <SidebarMenu>
              {Array.from({ length: 4 }, (_, i) => (
                <SidebarMenuItem key={i}>
                  <SidebarMenuSkeleton showIcon />
                </SidebarMenuItem>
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
