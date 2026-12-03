import type { ErrorComponentProps } from "@tanstack/react-router";
import { HabitatLogo } from "internal/brand";
import { Button } from "internal/components/ui";
import type { ReactNode } from "react";

// pageTitle names a page the way every pear page's tab reads, e.g.
// "Sign in · Habitat". Routes return it from head().
export function pageTitle(title: string) {
  return { meta: [{ title: `${title} · Habitat` }] };
}

// BrandShell frames every pear page: the Habitat mark above the page's own
// content, on the same muted background the app's sign-in page uses, so a
// person moving between the app and pear's sign-in and consent steps stays
// in one product.
export function BrandShell({ children }: { children: ReactNode }) {
  return (
    <div className="flex min-h-svh flex-col items-center bg-muted/40 px-4 text-foreground antialiased">
      <header className="mt-16 mb-10 flex items-center gap-2 sm:mt-24">
        <HabitatLogo size={32} />
        <span className="text-xl font-semibold tracking-tight">Habitat</span>
      </header>
      <main className="flex w-full flex-1 flex-col items-center pb-16">
        {children}
      </main>
    </div>
  );
}

function MessagePage({
  title,
  message,
  children,
}: {
  title: string;
  message: string;
  children?: ReactNode;
}) {
  return (
    <div className="flex w-full max-w-md flex-col gap-4" role="alert">
      <h1 className="text-2xl font-semibold">{title}</h1>
      <p className="text-sm text-muted-foreground">{message}</p>
      {children}
    </div>
  );
}

// ErrorPage is what a page shows when it can't load, e.g. a sign-in request
// that expired. It keeps the brand frame instead of the router's bare
// default.
export function ErrorPage({ error }: ErrorComponentProps) {
  return (
    <MessagePage
      title="Something went wrong"
      message={
        error instanceof Error && error.message
          ? error.message
          : "This page couldn't load."
      }
    >
      <p className="text-sm text-muted-foreground">
        Go back to the app you came from and try again.
      </p>
    </MessagePage>
  );
}

export function NotFoundPage() {
  return (
    <MessagePage
      title="Page not found"
      message="There's nothing at this address."
    >
      <Button
        variant="secondary"
        className="self-start"
        onClick={() => window.history.back()}
      >
        Go back
      </Button>
    </MessagePage>
  );
}
