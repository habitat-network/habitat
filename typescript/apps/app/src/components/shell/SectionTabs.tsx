import { Link, useRouterState } from "@tanstack/react-router";
import { cn } from "@/lib/cn";

// SectionTabs joins pages that share one sidebar item (Group settings, MCP)
// with a row of tabs under the page header. Each tab is its own route, so
// every page keeps its URL.

type SectionPath =
  | "/g/$org/settings"
  | "/g/$org/members"
  | "/g/$org/roles"
  | "/g/$org/mcp"
  | "/g/$org/activity";

export interface SectionTab {
  to: SectionPath;
  label: string;
}

export const SETTINGS_TABS: SectionTab[] = [
  { to: "/g/$org/settings", label: "General" },
  { to: "/g/$org/members", label: "Members" },
  { to: "/g/$org/roles", label: "Roles & access" },
];

export const MCP_TABS: SectionTab[] = [
  { to: "/g/$org/mcp", label: "Servers" },
  { to: "/g/$org/activity", label: "Activity" },
];

export function SectionTabs({
  org,
  tabs,
}: {
  org: string;
  tabs: SectionTab[];
}) {
  const pathname = useRouterState({ select: (s) => s.location.pathname });
  const base = `/g/${encodeURIComponent(org)}`;
  return (
    <nav className="flex gap-4 border-b px-4">
      {tabs.map((tab) => {
        const href = tab.to.replace("/g/$org", base);
        const active = pathname === href || pathname.startsWith(`${href}/`);
        return (
          <Link
            key={tab.to}
            to={tab.to}
            params={{ org }}
            aria-current={active ? "page" : undefined}
            className={cn(
              "-mb-px border-b-2 py-2.5 text-sm transition-colors",
              active
                ? "border-foreground font-medium text-foreground"
                : "border-transparent text-muted-foreground hover:text-foreground",
            )}
          >
            {tab.label}
          </Link>
        );
      })}
    </nav>
  );
}
