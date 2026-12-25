import { Head } from "@inertiajs/react";

// The account chooser. pear (internal/oauthserver,
// OAuthServer.sessionChoosePage) sends a person here when several people are
// signed in to this browser and a page doesn't say which it is for.
type Props = {
  accounts: {
    did: string;
    handle: string;
    // The page to return to, acting as this account.
    href: string;
  }[];
  // Sign-in for someone not listed, returning to the same page.
  another: string;
};

export default function ChooseAccountPage({ accounts, another }: Props) {
  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title="Choose an account" />
      <h1 className="text-2xl font-semibold">Choose an account</h1>
      <ul className="flex flex-col gap-2">
        {accounts.map((account) => (
          <li key={account.did}>
            <a
              href={account.href}
              className="block rounded-md border bg-background px-4 py-3 text-sm font-medium hover:bg-muted"
            >
              {account.handle}
            </a>
          </li>
        ))}
      </ul>
      <a href={another} className="text-sm underline underline-offset-4">
        Use another account
      </a>
    </div>
  );
}
