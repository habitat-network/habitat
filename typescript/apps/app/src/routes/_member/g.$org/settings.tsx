import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { createFileRoute, useNavigate } from "@tanstack/react-router";
import {
  Button,
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
  Field,
  FieldLabel,
  Input,
  Textarea,
  toast,
} from "internal/components/ui";
import { useState } from "react";
import { useForm } from "react-hook-form";
import { GroupAvatarField } from "@/components/groups/GroupAvatarField";
import { PageBody, PageHeader } from "@/components/shell/PageHeader";
import { SETTINGS_TABS, SectionTabs } from "@/components/shell/SectionTabs";
import { groupLabel, groupQuery, myGroupsQuery } from "@/lib/queries/groups";
import {
  leaveGroup,
  resetGroupIndex,
  updateGroupProfile,
} from "@/server/fns/groups";

// Group settings: the group's public profile, its avatar, name and
// description (editable by members whose roles may edit it), rebuilding the
// app's copy of its data (for members who may change its settings), and
// leaving it.

export const Route = createFileRoute("/_member/g/$org/settings")({
  loader: ({ context, params }) =>
    context.queryClient.ensureQueryData(groupQuery({ org: params.org })),
  component: SettingsPage,
});

function SettingsPage() {
  const { org } = Route.useParams();
  const { data: group } = useSuspenseQuery(groupQuery({ org }));
  return (
    <>
      <PageHeader title="Group settings" description={groupLabel(group)} />
      <SectionTabs org={org} tabs={SETTINGS_TABS} />
      <PageBody className="flex max-w-3xl flex-col gap-6">
        <GroupProfileCard
          org={org}
          avatarUrl={group.avatarUrl}
          initial={{
            name: group.name ?? "",
            description: group.description ?? "",
          }}
          canEdit={group.can.editAbout}
        />
        {group.can.editConfig && <ResetIndexCard org={org} />}
        <LeaveCard org={org} name={groupLabel(group)} />
      </PageBody>
    </>
  );
}

function GroupProfileCard({
  org,
  avatarUrl,
  initial,
  canEdit,
}: {
  org: string;
  avatarUrl: string | null;
  initial: { name: string; description: string };
  canEdit: boolean;
}) {
  const queryClient = useQueryClient();
  const {
    register,
    handleSubmit,
    reset,
    formState: { isValid },
  } = useForm<typeof initial>({ mode: "onChange", defaultValues: initial });
  const save = useMutation({
    mutationFn: (v: typeof initial) =>
      updateGroupProfile({ data: { org, ...v } }),
    onSuccess: async (_, v) => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ["group", org] }),
        queryClient.invalidateQueries({ queryKey: myGroupsQuery.queryKey }),
      ]);
      reset(v);
      toast.add({ type: "success", title: "Saved the group's profile" });
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't save",
        description: e.message,
      }),
  });
  return (
    <form onSubmit={handleSubmit((v) => save.mutate(v))}>
      <Card>
        <CardHeader>
          <CardDescription>
            This is your group's profile describing who you are and the purpose
            of your group. Customize it here!
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <GroupAvatarField
            org={org}
            name={initial.name || undefined}
            avatarUrl={avatarUrl}
            canEdit={canEdit}
          />
          <Field>
            <FieldLabel htmlFor="group-name">Name</FieldLabel>
            <Input
              id="group-name"
              disabled={!canEdit}
              {...register("name", { validate: (v) => v.trim() !== "" })}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="group-description">Description</FieldLabel>
            <Textarea
              id="group-description"
              disabled={!canEdit}
              {...register("description")}
            />
          </Field>
        </CardContent>
        {canEdit && (
          <CardFooter className="justify-end">
            <Button type="submit" disabled={save.isPending || !isValid}>
              Save profile
            </Button>
          </CardFooter>
        )}
      </Card>
    </form>
  );
}

// ResetIndexCard throws away the app's copy of the group's docs, files and
// apps and rebuilds it from the group's spaces (see resetGroupIndex).
function ResetIndexCard({ org }: { org: string }) {
  const queryClient = useQueryClient();
  const [confirming, setConfirming] = useState(false);
  const reset = useMutation({
    mutationFn: () => resetGroupIndex({ data: { org } }),
    onSuccess: async () => {
      setConfirming(false);
      // Every cached list of the group's docs, files and apps is now stale.
      await queryClient.invalidateQueries();
      toast.add({
        type: "success",
        title: "Rebuilding the group's data",
        description:
          "Docs, files and apps will reappear over the next few minutes.",
      });
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't reset the group's data",
        description: e.message,
      }),
  });
  return (
    <Card>
      <CardHeader>
        <CardTitle>Rebuild app data</CardTitle>
        <CardDescription>
          Clears what this app has stored about the group's docs, files and
          apps, then reloads it all from the group's spaces. Use it if docs or
          files are missing or won't open. Nothing in the group itself is
          deleted, but its docs and files may be missing for a few minutes while
          it reloads.
        </CardDescription>
      </CardHeader>
      <CardFooter className="justify-end gap-2">
        {confirming && (
          <Button variant="outline" onClick={() => setConfirming(false)}>
            Cancel
          </Button>
        )}
        <Button
          variant="destructive"
          disabled={reset.isPending}
          onClick={() => (confirming ? reset.mutate() : setConfirming(true))}
        >
          {confirming ? "Yes, rebuild app data" : "Rebuild app data"}
        </Button>
      </CardFooter>
    </Card>
  );
}

function LeaveCard({ org, name }: { org: string; name: string }) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [confirming, setConfirming] = useState(false);
  const leave = useMutation({
    mutationFn: () => leaveGroup({ data: { org } }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: myGroupsQuery.queryKey });
      await navigate({ to: "/organizations" });
      // After leaving the page: its suspense queries would refetch (and
      // fail with NotAMember) if the group went away while it was mounted.
      queryClient.removeQueries({ queryKey: ["group", org] });
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't leave the group",
        description: e.message,
      }),
  });
  return (
    <Card>
      <CardHeader>
        <CardTitle>Leave {name}</CardTitle>
        <CardDescription>
          You'll lose access to its docs and files. Someone would need to invite
          you again.
        </CardDescription>
      </CardHeader>
      <CardFooter className="justify-end gap-2">
        {confirming && (
          <Button variant="outline" onClick={() => setConfirming(false)}>
            Cancel
          </Button>
        )}
        <Button
          variant="destructive"
          disabled={leave.isPending}
          onClick={() => (confirming ? leave.mutate() : setConfirming(true))}
        >
          {confirming ? "Yes, leave the group" : "Leave group"}
        </Button>
      </CardFooter>
    </Card>
  );
}
