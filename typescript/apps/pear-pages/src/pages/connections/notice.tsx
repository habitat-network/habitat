import { Head } from "@inertiajs/react";

// The connection page for a link that can't be followed now: only an admin
// may connect the account for the organization, or the provider isn't set
// up for it.
type Props = {
  kind: "adminRequired" | "notSetUp";
  signedInAs: string;
  providerName: string;
  orgName: string;
};

export default function ConnectionNoticePage({
  kind,
  providerName,
  orgName,
}: Props) {
  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title={`Connect ${providerName}`} />
      <h1 className="text-2xl font-semibold">
        Connect {providerName} to {orgName}
      </h1>
      <p>
        {kind === "adminRequired"
          ? `An admin of ${orgName} must connect ${providerName} for the organization.`
          : `${providerName} isn't set up for ${orgName} yet. Ask an admin of ${orgName} to set it up.`}
      </p>
    </div>
  );
}
