import { useForm } from "@inertiajs/react";
import { Button } from "internal/components/ui";

// SignedInAs says who a page an app links to is acting as, and lets them
// switch to another account or sign out.
export function SignedInAs({
  person,
  switchAccount,
  self,
}: {
  person: { did: string; handle: string };
  // The account chooser, returning to the page.
  switchAccount: string;
  // The page's URL, where signing out returns to.
  self: string;
}) {
  const signOut = useForm({ did: person.did, return: self });
  return (
    <div className="flex flex-wrap items-center gap-2 text-sm text-muted-foreground">
      <span className="mr-auto break-all">
        {`Signed in as ${person.handle}`}
      </span>
      <a href={switchAccount} className="underline underline-offset-4">
        Switch account
      </a>
      <Button
        type="button"
        variant="outline"
        size="sm"
        disabled={signOut.processing}
        onClick={() => signOut.post("/ui/session/sign-out")}
      >
        Sign out
      </Button>
    </div>
  );
}
