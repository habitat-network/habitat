import { Head } from "@inertiajs/react";
import { Button } from "internal/components/ui";
import { SignedInBar } from "@/components/SignedInBar";

// The connection page for a link meant for someone else than the person
// signed in to pear. It shows nothing of the link but who it is for.
type Props = {
  signedInAs: string;
  linkFor: string;
  // Signing out returns here: sign-in as linkFor, then back to the link.
  switchTo: string;
};

export default function WrongPersonPage({
  signedInAs,
  linkFor,
  switchTo,
}: Props) {
  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title="Switch account" />
      <SignedInBar signedInAs={signedInAs} returnTo={switchTo} />
      <p>
        You are signed in as <span className="font-medium">{signedInAs}</span>.
        This link is for <span className="font-medium">{linkFor}</span>.
      </p>
      <p className="text-sm text-muted-foreground">
        Sign out to continue as {linkFor}.
      </p>
      <Button
        type="button"
        variant="outline"
        className="self-start"
        onClick={() => window.history.back()}
      >
        Go back
      </Button>
    </div>
  );
}
