import { useForm } from "@inertiajs/react";
import { Button } from "internal/components/ui";
import type { FormEvent } from "react";

// SignedInBar names who pear's session belongs to, with a way to sign out.
// Signing out ends the session and goes to returnTo, a path on pear.
export function SignedInBar({
  signedInAs,
  returnTo,
}: {
  signedInAs: string;
  returnTo: string;
}) {
  const form = useForm({ return: returnTo });
  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    form.post("/ui/session/sign-out");
  };
  return (
    <form
      onSubmit={onSubmit}
      className="flex items-center justify-between gap-2 text-sm text-muted-foreground"
    >
      <span>
        Signed in as{" "}
        <span className="font-medium text-foreground">{signedInAs}</span>
      </span>
      <Button
        type="submit"
        variant="outline"
        size="sm"
        disabled={form.processing}
      >
        Sign out
      </Button>
    </form>
  );
}
