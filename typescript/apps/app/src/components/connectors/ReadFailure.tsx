import { useQueryErrorResetBoundary } from "@tanstack/react-query";
import { CatchBoundary } from "@tanstack/react-router";
import { Button, Skeleton } from "internal/components/ui";
import { Suspense, useState, type ReactNode } from "react";
import { SIGN_IN_AGAIN, STATE_UNREADABLE, UNREACHABLE } from "@/lib/connectors";

// ReadFailure says what can't be shown, with a button to try again. A member
// whose sign-in is too old gets a link to sign in instead, as trying again
// doesn't help.
export function ReadFailure({
  message,
  onRetry,
}: {
  message: string;
  onRetry: () => unknown;
}) {
  const [isTrying, setIsTrying] = useState(false);
  const tryAgain = async () => {
    setIsTrying(true);
    try {
      await onRetry();
    } finally {
      setIsTrying(false);
    }
  };
  return (
    <div className="flex flex-wrap items-center gap-3">
      <p role="alert" className="text-sm" data-testid="connectors-failure">
        {message}
      </p>
      {message === SIGN_IN_AGAIN ? (
        <Button size="sm" variant="outline" render={<a href="/login" />}>
          Sign in
        </Button>
      ) : (
        <Button
          size="sm"
          variant="outline"
          onClick={() => void tryAgain()}
          disabled={isTrying}
        >
          Try again
        </Button>
      )}
    </div>
  );
}

// ConnectorBoundary keeps what goes wrong with one connector, or takes long,
// from the others.
export function ConnectorBoundary({ children }: { children: ReactNode }) {
  const queryErrors = useQueryErrorResetBoundary();
  return (
    <CatchBoundary
      getResetKey={() => "connector"}
      errorComponent={({ error, reset }) => (
        <ReadFailure
          message={messageOf(error)}
          onRetry={() => {
            queryErrors.reset();
            reset();
          }}
        />
      )}
    >
      <Suspense fallback={<Skeleton className="h-24" />}>{children}</Suspense>
    </CatchBoundary>
  );
}

// The other connectors were reached, so this is about the one.
const messageOf = (error: unknown) =>
  error instanceof Error && error.message !== UNREACHABLE
    ? error.message
    : STATE_UNREADABLE;
