import { HeadContent, Outlet, createRootRoute } from "@tanstack/react-router";
import { habitatLogoUrl } from "internal/brand";
import { BrandShell, ErrorPage, NotFoundPage } from "@/components/Brand";

export const Route = createRootRoute({
  head: () => ({
    meta: [{ title: "Habitat" }],
    links: [{ rel: "icon", type: "image/svg+xml", href: habitatLogoUrl }],
  }),
  component: RootComponent,
  errorComponent: (props) => (
    <BrandShell>
      <ErrorPage {...props} />
    </BrandShell>
  ),
  notFoundComponent: NotFoundPage,
});

function RootComponent() {
  return (
    <>
      <HeadContent />
      <BrandShell>
        <Outlet />
      </BrandShell>
    </>
  );
}
