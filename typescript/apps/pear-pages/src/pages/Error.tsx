import { Head } from "@inertiajs/react";
import { ErrorPage, NotFoundPage } from "@/components/Brand";

// Error is the page pear renders when a request fails (inertia.Middleware's
// ErrorPage), e.g. a sign-in request that expired or belongs to another
// browser. pear replaces 5xx messages with "Server Error" outside debug mode.
export default function ErrorView({
  error,
  clientPage,
}: {
  error: { status: number; message: string };
  // Where the org's own app is set up, for a connector that needs one and a
  // person who may do it.
  clientPage?: string;
}) {
  // A 404 a handler explains says what wasn't found. Without one, pear sends
  // the status phrase.
  if (
    error.status === 404 &&
    (!error.message || error.message === "Not Found")
  ) {
    return (
      <>
        <Head title="Page not found" />
        <NotFoundPage />
      </>
    );
  }
  return (
    <>
      <Head title="Something went wrong" />
      <ErrorPage message={error.message}>
        {clientPage && (
          <a href={clientPage} className="text-sm underline underline-offset-4">
            Set up the organization's own app
          </a>
        )}
      </ErrorPage>
    </>
  );
}
