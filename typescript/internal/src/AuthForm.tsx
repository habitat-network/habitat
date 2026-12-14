import type { AuthManager } from "./authManager";
import { hasXrpcError } from "./emailSignIn";
import SignInForm, { EMAIL_DOMAIN_NOT_FOUND_MESSAGE } from "./SignInForm";

interface AuthFormProps {
  authManager: AuthManager;
  redirectUrl: string;
  serverError?: string;
  defaultHandle?: string;
  orgLoginUrl?: string;
}

// AuthForm is SignInForm signing in through the browser OAuth client.
export default function AuthForm({
  authManager,
  redirectUrl,
  ...props
}: AuthFormProps) {
  return (
    <SignInForm
      {...props}
      onSubmit={async (loginHint) => {
        try {
          await authManager.login(loginHint, redirectUrl);
        } catch (err) {
          // What the habitat identity resolver answers for an email that has no
          // identity and can't get one by signing in.
          if (loginHint.includes("@") && hasXrpcError(err, "DidNotFound")) {
            throw new Error(EMAIL_DOMAIN_NOT_FOUND_MESSAGE, { cause: err });
          }
          throw err;
        }
      }}
    />
  );
}
