import { Head } from "@inertiajs/react";

// Where the connection page ends when there is no app to go back to (see
// internal/oauthserver).
export default function DonePage({
  heading,
  message,
}: {
  heading: string;
  message: string;
}) {
  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title={heading} />
      <h1 className="text-2xl font-semibold">{heading}</h1>
      <p className="text-sm text-muted-foreground">{message}</p>
    </div>
  );
}
