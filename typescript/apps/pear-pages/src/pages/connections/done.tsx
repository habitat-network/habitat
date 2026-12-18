import { Head } from "@inertiajs/react";

// Where the connection page ends when the app's link had no return address
// pear could check.
export default function ConnectionDonePage({
  providerName,
}: {
  // The provider just connected, "" after a cancel.
  providerName: string;
}) {
  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title="Done" />
      <h1 className="text-2xl font-semibold">Done</h1>
      <p>
        {providerName ? `${providerName} is connected. ` : ""}You can close this
        tab.
      </p>
    </div>
  );
}
