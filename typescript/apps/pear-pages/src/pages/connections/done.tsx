import { Head } from "@inertiajs/react";

// Where the connection page ends when there is no app to go back to (see
// internal/oauthserver).
export default function DonePage({ message }: { message: string }) {
  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title="Done" />
      <h1 className="text-2xl font-semibold">Done</h1>
      <p className="text-sm text-muted-foreground">{message}</p>
    </div>
  );
}
