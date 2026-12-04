import { createFileRoute } from "@tanstack/react-router";
import { HabitatLogo, SignInForm } from "internal";
import { z } from "zod";
import { FeatureCarousel } from "@/components/login/FeatureCarousel";
import { startLogin } from "@/server/fns/auth";

export const Route = createFileRoute("/login")({
  validateSearch: z.object({ error: z.string().optional() }),
  component() {
    const { error } = Route.useSearch();
    return (
      <div className="flex min-h-svh flex-col items-center bg-muted/40">
        <div className="mt-24 flex flex-col items-center gap-3 text-center">
          <HabitatLogo size={48} />
          <h1 className="text-2xl font-semibold tracking-tight">Habitat</h1>
          <p className="max-w-sm text-sm text-muted-foreground">
            To connect your work email,{" "}
            <a
              href="mailto:hello@habitat.network"
              className="underline underline-offset-2 hover:text-foreground"
            >
              reach out
            </a>{" "}
            and we'll get you setup. Otherwise, you can create an AT Protocol
            account on{" "}
            <a
              href="https://bsky.app"
              className="underline underline-offset-2 hover:text-foreground"
            >
              Bluesky
            </a>{" "}
            or another{" "}
            <a
              href="https://atmosphereaccount.com/hosts"
              className="underline underline-offset-2 hover:text-foreground"
            >
              account provider
            </a>
            !
          </p>
        </div>
        <div className="w-full [&>div]:py-10">
          <SignInForm
            serverError={error}
            onSubmit={async (handle) => {
              const { redirectUrl } = await startLogin({ data: { handle } });
              window.location.href = redirectUrl;
              // Keep the button in its loading state while the browser navigates.
              await new Promise(() => {});
            }}
          />
        </div>
        <div className="mb-16 flex w-full justify-center px-4">
          <FeatureCarousel />
        </div>
      </div>
    );
  },
});
