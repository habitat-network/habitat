import { Head, useForm } from "@inertiajs/react";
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
import { CredentialSection } from "@/components/CredentialSection";
import {
  chosenConnections,
  type CredentialEntry,
  type CredentialError,
} from "@/components/credentials";
import { RedirectNote } from "@/components/RedirectNote";
import { ScopeAccordion } from "@/components/ScopeAccordion";
import {
  fallbackDescribed,
  sectionsFor,
  signsIn,
  type DescribedScope,
  type SpaceTypes,
} from "@/components/scopes";
import { ChevronDown, ShieldAlert, UserRound } from "lucide-react";
import { type FormEvent, useMemo, useState } from "react";

type Props = {
  request: string;
  // Who the page is shown for: the account, and the member who signed in if it
  // is a group. pear takes an answer only while the request is still for them.
  account: string;
  member: string;
  scopes: string[];
  // described and spaceTypes resolve the scopes for display; see
  // scope.Describe. described can hold access that comes without a scope: the
  // MCP server's, for a client registered with pear, or one with a metadata
  // document that signs in at the MCP endpoint.
  described?: DescribedScope[];
  spaceTypes?: SpaceTypes;
  // credentials has one entry per credential: scope requested; see
  // internal/connections. credentialError is a failed in-place connect.
  credentials?: CredentialEntry[];
  credentialError?: CredentialError;
  clientId: string;
  clientName: string;
  clientUri: string;
  logoUri: string;
  tosUri: string;
  policyUri: string;
  // Where the answer goes; see RedirectNote.
  redirectTarget?: string;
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

// Another tab may change who the request is for. The page then starts over, so
// that nothing chosen or typed for one account is sent for another.
export default function ConsentPage(props: Props) {
  return (
    <Consent
      key={[props.request, props.account, props.member].join(" ")}
      {...props}
    />
  );
}

function Consent({
  request,
  account,
  member,
  scopes,
  described,
  spaceTypes,
  credentials,
  credentialError,
  clientId,
  clientName,
  clientUri,
  logoUri,
  tosUri,
  policyUri,
  redirectTarget,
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

  const entries = credentials ?? [];
  const identifies = signsIn(describedScopes);
  const listsAccess = identifies || sections.length > 0 || entries.length > 0;
  const [ticked, setTicked] = useState<Record<string, string[]>>({});
  const form = useForm({ request, account, member });
  form.transform((data) => ({
    ...data,
    credentials: chosenConnections(entries, ticked),
  }));
  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    form.post("/ui/authorize/consent");
  };
  const denial = useForm({ request });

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
            {listsAccess
              ? `${displayName} is asking for permission to:`
              : `${displayName} wants to sign you in with your account.`}
          </p>

          {identifies && (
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

          <CredentialSection
            fields={{ request, account, member }}
            entries={entries}
            ticked={ticked}
            onTick={(provider, ids) =>
              setTicked((t) => ({ ...t, [provider]: ids }))
            }
            error={credentialError}
          />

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
                  {scopes.length === 0 && <p className="text-xs">None</p>}
                </div>
              </div>
            </CollapsibleContent>
          </Collapsible>
        </CardContent>
      </Card>

      {/* pear answers with inertia.Location, so the browser leaves for the
          app as a full page visit. */}
      <form onSubmit={onSubmit}>
        <fieldset
          disabled={form.processing || denial.processing}
          className="flex flex-col gap-4"
        >
          <RedirectNote target={redirectTarget} />
          <Button type="submit">
            {form.processing ? "Authorizing..." : "Authorize"}
          </Button>
          <Button
            type="button"
            variant="outline"
            onClick={() => denial.post("/ui/authorize/consent/deny")}
          >
            {denial.processing ? "Denying..." : "Deny"}
          </Button>
        </fieldset>
      </form>
    </div>
  );
}
