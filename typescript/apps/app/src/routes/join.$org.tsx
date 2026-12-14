import { isValidDid, type DidString } from "@atproto/syntax";
import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import {
  createFileRoute,
  notFound,
  redirect,
  useNavigate,
  useRouter,
} from "@tanstack/react-router";
import { HabitatLogo, OrgAvatar, SignInForm } from "internal";
import { Button, Card, CardContent, toast } from "internal/components/ui";
import posthog from "posthog-js";
import type { ReactNode } from "react";
import {
  groupQuery,
  myGroupsQuery,
  myInvitesQuery,
} from "@/lib/queries/groups";
import {
  getMemberIfSignedIn,
  signOut,
  startLogin,
  type Member,
} from "@/server/fns/auth";
import { acceptInvite } from "@/server/fns/groups";

// Where an invite's link leads (see joinLink): someone invited to the group
// signs in and accepts. It's outside the _member layout, since they usually
// arrive signed out. The link itself grants nothing: accepting needs the
// invite in the account's own inbox.
export const Route = createFileRoute("/join/$org")({
  params: {
    parse: ({ org }) => {
      if (!isValidDid(org)) throw notFound();
      return { org };
    },
  },
  beforeLoad: async () => ({ member: await getMemberIfSignedIn() }),
  // Read fresh: the invite may have been sent since they were last read.
  loader: async ({ context, params }) => {
    if (!context.member) return;
    const [groups] = await Promise.all([
      context.queryClient.fetchQuery({ ...myGroupsQuery, staleTime: 0 }),
      context.queryClient.fetchQuery({ ...myInvitesQuery, staleTime: 0 }),
    ]);
    if (groups.some((g) => g.did === params.org)) {
      throw redirect({ to: "/g/$org", params });
    }
  },
  // As for _member: the server would hold the page until these finish.
  ssr: false,
  component: JoinPage,
});

function JoinPage() {
  const { org } = Route.useParams();
  const { member } = Route.useRouteContext();
  return (
    <div className="flex min-h-svh flex-col items-center bg-muted/40 px-4">
      <div className="mt-24 mb-10 flex flex-col items-center gap-3 text-center">
        <HabitatLogo size={48} />
        <h1 className="max-w-md text-2xl font-semibold tracking-tight">
          {member
            ? "Join an organization on Habitat"
            : "You've been invited to join an organization on Habitat"}
        </h1>
        {!member && (
          <p className="max-w-sm text-sm text-muted-foreground">
            Sign in with the email or handle that was invited.
          </p>
        )}
      </div>
      {member ? (
        <Invite org={org} member={member} />
      ) : (
        <div className="w-full [&>div]:py-0">
          <SignInForm
            onSubmit={async (handle) => {
              const { redirectUrl } = await startLogin({
                data: { handle, joinOrg: org },
              });
              window.location.href = redirectUrl;
              // Keep the button in its loading state while the browser navigates.
              await new Promise(() => {});
            }}
          />
        </div>
      )}
    </div>
  );
}

// Invite is the signed-in member's invite to the group, if they have one.
function Invite({ org, member }: { org: DidString; member: Member }) {
  const navigate = useNavigate();
  const router = useRouter();
  const queryClient = useQueryClient();
  const {
    data: invites,
    isFetching,
    refetch,
  } = useSuspenseQuery(myInvitesQuery);
  const invite = invites.find((i) => i.org === org);

  const accept = useMutation({
    mutationFn: (id: string) => acceptInvite({ data: { org, invite: id } }),
    onSuccess: async () => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: myGroupsQuery.queryKey }),
        queryClient.invalidateQueries({ queryKey: myInvitesQuery.queryKey }),
        queryClient.invalidateQueries({
          queryKey: groupQuery({ org }).queryKey,
        }),
      ]);
      await navigate({ to: "/g/$org", params: { org } });
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't join",
        description: e.message,
      }),
  });
  const switchAccount = useMutation({
    mutationFn: () => signOut(),
    onSuccess: async () => {
      posthog.reset();
      queryClient.clear();
      await router.invalidate();
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't sign out",
        description: e.message,
      }),
  });

  const who = member.handle ?? member.did;
  const useAnother = (
    <Button
      variant="ghost"
      disabled={switchAccount.isPending}
      onClick={() => switchAccount.mutate()}
    >
      Use a different account
    </Button>
  );

  if (!invite) {
    return (
      <JoinCard>
        <p className="text-center text-sm break-words">
          No invite for {who}. Sign in with the email that was invited.
        </p>
        <Button loading={isFetching} onClick={() => refetch()}>
          Check again
        </Button>
        {useAnother}
      </JoinCard>
    );
  }
  return (
    <JoinCard>
      <div className="flex items-center gap-3">
        <OrgAvatar
          did={org}
          name={invite.orgName ?? undefined}
          avatarUrl={invite.orgAvatarUrl ?? undefined}
        />
        <div className="min-w-0">
          <p className="font-medium break-words">{invite.orgName ?? org}</p>
          <p className="truncate text-sm text-muted-foreground">
            Join as {who}
          </p>
        </div>
      </div>
      <Button
        loading={accept.isPending}
        onClick={() => accept.mutate(invite.invite)}
      >
        Accept
      </Button>
      {useAnother}
    </JoinCard>
  );
}

function JoinCard({ children }: { children: ReactNode }) {
  return (
    <Card className="w-full max-w-sm">
      <CardContent className="flex flex-col gap-4">{children}</CardContent>
    </Card>
  );
}
