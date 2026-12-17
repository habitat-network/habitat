import { Head } from "@inertiajs/react";
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardHeader,
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
  Separator,
} from "internal/components/ui";
import { ScopeAccordion } from "@/components/ScopeAccordion";
import {
  fallbackDescribed,
  sectionsFor,
  signsIn,
  type DescribedScope,
  type SpaceTypes,
} from "@/components/scopes";
import { ChevronDown, ShieldAlert, UserRound } from "lucide-react";
import { useMemo, useState } from "react";

type Props = {
  request: string;
  // The session's CSRF token, which the native form posts as _token.
  csrfToken: string;
  scopes: string[];
  // described and spaceTypes resolve the scopes for display; see
  // scope.Describe.
  described?: DescribedScope[];
  spaceTypes?: SpaceTypes;
  clientId: string;
  clientName: string;
  clientUri: string;
  logoUri: string;
  tosUri: string;
  policyUri: string;
};

// hostname pulls out just the domain of a URL for display, falling back to
// the raw string if it isn't a valid absolute URL (e.g. a bare client_id).
function hostname(uri: string): string | undefined {
  try {
    return new URL(uri).hostname;
  } catch {
    return undefined;
  }
}

export default function ConsentPage({
  request,
  csrfToken,
  scopes,
  described,
  spaceTypes,
  clientId,
  clientName,
  clientUri,
  logoUri,
  tosUri,
  policyUri,
}: Props) {
  const [showDetails, setShowDetails] = useState(false);
  const describedScopes = described ?? fallbackDescribed(scopes);
  const sections = useMemo(
    () => sectionsFor(describedScopes),
    [describedScopes],
  );

  const displayName = clientName || hostname(clientId) || clientId;
  const idHost = hostname(clientId);
  const uriHost = clientUri ? hostname(clientUri) : undefined;
  const identityMismatch = Boolean(idHost && uriHost && idHost !== uriHost);

  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title="Authorize access" />
      <h1 className="text-2xl font-semibold">Authorize access</h1>

      <Card>
        <CardHeader className="flex-row items-center gap-3">
          {logoUri && (
            <img
              src={logoUri}
              alt=""
              className="h-10 w-10 rounded-lg object-cover"
            />
          )}
          <div className="flex min-w-0 flex-col">
            <p className="truncate font-medium">{displayName}</p>
            {idHost && (
              <p className="truncate text-xs text-muted-foreground">{idHost}</p>
            )}
          </div>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {identityMismatch && (
            <div className="flex items-start gap-2 rounded-lg bg-destructive/10 p-3 text-xs text-destructive">
              <ShieldAlert className="mt-0.5 size-4 shrink-0" />
              <p>
                This app's homepage ({uriHost}) doesn't match the domain it
                registered from ({idHost}). Only continue if you trust this app.
              </p>
            </div>
          )}

          <p className="text-sm text-muted-foreground">
            {displayName} is asking for permission to:
          </p>

          {signsIn(describedScopes) && (
            <div className="flex items-center gap-3 px-4 text-sm">
              <UserRound
                className="size-5 shrink-0 text-muted-foreground"
                aria-hidden
              />
              <div className="flex flex-col gap-0.5">
                <span className="font-medium">Your account</span>
                <span className="text-xs text-muted-foreground">
                  Identify you by your account.
                </span>
              </div>
            </div>
          )}

          <ScopeAccordion sections={sections} spaceTypes={spaceTypes ?? {}} />

          {(tosUri || policyUri) && (
            <p className="text-xs text-muted-foreground">
              By continuing, you agree to {displayName}'s{" "}
              {tosUri && (
                <a
                  href={tosUri}
                  target="_blank"
                  rel="noreferrer"
                  className="underline underline-offset-4"
                >
                  Terms of Service
                </a>
              )}
              {tosUri && policyUri && " and "}
              {policyUri && (
                <a
                  href={policyUri}
                  target="_blank"
                  rel="noreferrer"
                  className="underline underline-offset-4"
                >
                  Privacy Policy
                </a>
              )}
              .
            </p>
          )}

          <Collapsible open={showDetails} onOpenChange={setShowDetails}>
            <CollapsibleTrigger className="flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground">
              <ChevronDown
                className={`size-3 transition-transform ${showDetails ? "rotate-180" : ""}`}
              />
              Technical details
            </CollapsibleTrigger>
            <CollapsibleContent>
              <Separator className="my-2" />
              <div className="flex flex-col gap-2">
                <p className="text-xs text-muted-foreground">Client ID</p>
                <p className="text-xs break-all">{clientId}</p>
                <p className="mt-1 text-xs text-muted-foreground">
                  Requested scopes
                </p>
                <div className="flex flex-wrap gap-1">
                  {scopes.map((s: string) => (
                    <Badge key={s} variant="outline" className="font-mono">
                      {s}
                    </Badge>
                  ))}
                </div>
              </div>
            </CollapsibleContent>
          </Collapsible>
        </CardContent>
      </Card>

      {/* A native form, not an Inertia visit: fosite answers the POST with
          a redirect to the app (or an error page), which an XHR can't
          follow. */}
      <form method="POST" action="/oauth/consent">
        <input type="hidden" name="_token" value={csrfToken} />
        <input type="hidden" name="request" value={request} />
        <fieldset className="flex flex-col gap-4">
          <Button type="submit">Authorize</Button>
        </fieldset>
      </form>
    </div>
  );
}
