import { createInertiaApp, Head } from "@inertiajs/react";
import { habitatLogoUrl } from "internal/brand";
import type { ComponentType, ReactNode } from "react";
import { BrandShell, pageTitle } from "./components/Brand";
import "./styles.css";

// Every page module under ./pages, by path, loaded when a visit needs it.
// pear names the page component with its path under pages/ (e.g.
// "authorize/consent"; see internal/authorize/browser.go).
const pages = import.meta.glob<{ default: ComponentType }>([
  "./pages/**/*.tsx",
  "!./pages/**/*.test.tsx",
]);

// Layout frames every page with the Habitat brand, so a person moving between
// the app and pear's sign-in and consent steps stays in one product.
function Layout({ children }: { children: ReactNode }) {
  return (
    <>
      <Head>
        <link rel="icon" type="image/svg+xml" href={habitatLogoUrl} />
      </Head>
      <BrandShell>{children}</BrandShell>
    </>
  );
}

void createInertiaApp({
  title: pageTitle,
  resolve: (name) => {
    const page = pages[`./pages/${name}.tsx`];
    if (!page) throw new Error(`pear-pages has no page ${name}`);
    return page().then((module) => module.default);
  },
  layout: () => Layout,
  strictMode: true,
});
