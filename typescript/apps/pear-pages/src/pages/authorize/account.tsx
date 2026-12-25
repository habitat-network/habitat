import { Head } from "@inertiajs/react";
import { HandleForm } from "@/components/HandleForm";
import { RedirectNote } from "@/components/RedirectNote";

// Asks for the account to sign in to an app with. pear (internal/authorize,
// Service.accountPage) sends a person here from either authorization endpoint
// when the app didn't say who they are, or only suggested it. The request prop
// names the app's request. Submitting sends them on to sign in, or to the
// member page for a group's handle, or back here with what is wrong with it.
type Props = {
  request: string;
  clientName: string;
  // Who to prefill: the app's login_hint. Empty for no one.
  loginHint: string;
  // Where the answer goes; see RedirectNote. Empty for an app that came
  // through the atproto endpoint, whose host the consent page shows.
  redirectTarget?: string;
};

export default function AccountPage({
  request,
  clientName,
  loginHint,
  redirectTarget,
}: Props) {
  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title="Sign in" />
      <h1 className="text-2xl font-semibold">Sign in to Habitat</h1>
      <p className="text-sm text-muted-foreground">
        {clientName ? (
          <>
            <span className="font-medium text-foreground">{clientName}</span>{" "}
            wants to connect to your Habitat data.
          </>
        ) : (
          "An application wants to connect to your Habitat data."
        )}{" "}
        Enter your handle to sign in.
      </p>
      <HandleForm
        action="/ui/authorize/account"
        fields={{ request }}
        defaultHandle={loginHint}
      >
        <RedirectNote target={redirectTarget} />
      </HandleForm>
    </div>
  );
}
