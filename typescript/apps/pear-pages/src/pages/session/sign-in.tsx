import { Head } from "@inertiajs/react";
import { HandleForm } from "@/components/HandleForm";

// Sign-in outside an app's authorization request. pear
// (internal/signin, Service.sessionSignInPage) sends a person here
// when a page needs someone who isn't signed in to this browser. Submitting
// sends them to sign in with their login provider, then back to the path in
// the return prop.
type Props = {
  return: string;
  // Who to prefill: the page's login_hint. Empty for no one.
  loginHint: string;
};

export default function SignInPage({ return: returnPath, loginHint }: Props) {
  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title="Sign in" />
      <h1 className="text-2xl font-semibold">Sign in to Habitat</h1>
      <p className="text-sm text-muted-foreground">
        Enter your handle to continue.
      </p>
      <HandleForm
        action="/ui/session/sign-in"
        fields={{ return: returnPath }}
        defaultHandle={loginHint}
      />
    </div>
  );
}
