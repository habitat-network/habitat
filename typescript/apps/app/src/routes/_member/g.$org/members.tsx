import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { createFileRoute, useNavigate } from "@tanstack/react-router";
import { Controller, useForm } from "react-hook-form";
import { z } from "zod";
import { HandleCombobox, UserAvatar } from "internal";
import {
  Badge,
  Button,
  Card,
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  Field,
  FieldError,
  FieldLabel,
  Input,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
  toast,
} from "internal/components/ui";
import { MailPlus, MoreVertical, UserMinus } from "lucide-react";
import { useState } from "react";
import {
  EmptyState,
  PageBody,
  PageHeader,
} from "@/components/shell/PageHeader";
import { identityResolverUrl } from "@/hooks/useProfiles";
import { joinLink } from "@/lib/joinLink";
import { groupLabel, groupQuery } from "@/lib/queries/groups";
import {
  groupInvitesQuery,
  membersQuery,
  rolesQuery,
} from "@/lib/queries/members";
import {
  assignRoles,
  inviteMember,
  removeMember,
  revokeInvite,
  type MemberView,
  type RoleView,
} from "@/server/fns/manage";

// Members: the group's roster and its outstanding invites. pear checks
// every change (invite, role.assign, removal); the page only hides controls
// the member's roles don't grant.

export const Route = createFileRoute("/_member/g/$org/members")({
  validateSearch: z.object({ tab: z.enum(["members", "invites"]).optional() }),
  loader: ({ context, params }) =>
    Promise.all([
      context.queryClient.ensureQueryData(groupQuery({ org: params.org })),
      context.queryClient.ensureQueryData(membersQuery({ org: params.org })),
      context.queryClient.ensureQueryData(
        groupInvitesQuery({ org: params.org }),
      ),
      context.queryClient.ensureQueryData(rolesQuery({ org: params.org })),
    ]),
  component: MembersPage,
});

const dateFormat = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  year: "numeric",
});

function MembersPage() {
  const { org } = Route.useParams();
  const { tab = "members" } = Route.useSearch();
  const navigate = useNavigate({ from: Route.fullPath });
  const { member } = Route.useRouteContext();
  const { data: group } = useSuspenseQuery(groupQuery({ org }));
  const { data: members } = useSuspenseQuery(membersQuery({ org }));
  const { data: invites } = useSuspenseQuery(groupInvitesQuery({ org }));
  const { data: roles } = useSuspenseQuery(rolesQuery({ org }));
  const { can } = group;
  // The roles the signed-in member may assign: removing someone takes every
  // role they hold, so it needs each one here as well as can.removeMembers.
  const assignable = new Set(
    (roles?.roles ?? [])
      .filter((r) => group.myRoles.includes(r.id))
      .flatMap((r) => r.canAssign),
  );
  const canRemove = (m: MemberView) =>
    can.removeMembers &&
    m.did !== member.did &&
    (assignable.has("*") || m.roles.every((r) => assignable.has(r)));

  return (
    <>
      <PageHeader
        title="Members"
        description={`${members.length} in ${groupLabel(group)}`}
      >
        {can.invite && <InviteDialog org={org} />}
      </PageHeader>
      <PageBody>
        <Tabs
          value={tab}
          onValueChange={(v) =>
            navigate({
              search: { tab: v === "members" ? undefined : (v as "invites") },
            })
          }
        >
          <TabsList>
            <TabsTrigger value="members">
              Members · {members.length}
            </TabsTrigger>
            <TabsTrigger value="invites">
              Invites · {invites.length}
            </TabsTrigger>
          </TabsList>
          <TabsContent value="members" className="mt-4">
            <Card className="overflow-hidden p-0">
              <Table>
                <TableHeader className="bg-muted/40">
                  <TableRow className="hover:bg-transparent">
                    <TableHead className="w-full pl-5">Member</TableHead>
                    <TableHead>Roles</TableHead>
                    <TableHead className="hidden md:table-cell">
                      Since
                    </TableHead>
                    <TableHead className="w-10 pr-5">
                      <span className="sr-only">Actions</span>
                    </TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {members.map((m) => (
                    <MemberRow
                      key={m.did}
                      org={org}
                      member={m}
                      isMe={m.did === member.did}
                      roles={roles?.roles ?? []}
                      canAssign={can.assignRoles}
                      canRemove={canRemove(m)}
                    />
                  ))}
                </TableBody>
              </Table>
            </Card>
          </TabsContent>
          <TabsContent value="invites" className="mt-4">
            {invites.length === 0 ? (
              <EmptyState icon={<MailPlus />} title="No pending invites">
                {can.invite
                  ? "Invite someone by their handle or email, then send them the link."
                  : "Members with the invite permission can invite people here."}
              </EmptyState>
            ) : (
              <Card className="overflow-hidden p-0">
                <Table>
                  <TableHeader className="bg-muted/40">
                    <TableRow className="hover:bg-transparent">
                      <TableHead className="w-full pl-5">Invitee</TableHead>
                      <TableHead className="pr-5" />
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {invites.map((i) => {
                      const handle = i.inviteeHandle ?? undefined;
                      const name = i.inviteeName ?? undefined;
                      return (
                        <TableRow key={i.id}>
                          <TableCell className="max-w-0 pl-5">
                            <div className="flex min-w-0 items-center gap-3">
                              <UserAvatar
                                actor={{
                                  did: i.invitee,
                                  handle,
                                  displayName: name || undefined,
                                  avatar: i.inviteeAvatarUrl ?? undefined,
                                }}
                                size="sm"
                              />
                              <div className="min-w-0">
                                <p className="truncate font-medium">
                                  {name || handle || i.invitee}
                                </p>
                                {handle && (
                                  <p className="truncate text-xs text-muted-foreground">
                                    @{handle}
                                  </p>
                                )}
                              </div>
                            </div>
                          </TableCell>
                          <TableCell className="pr-5 text-right">
                            <CopyLinkButton org={org} variant="ghost" />
                            <RevokeButton org={org} id={i.id} />
                          </TableCell>
                        </TableRow>
                      );
                    })}
                  </TableBody>
                </Table>
              </Card>
            )}
          </TabsContent>
        </Tabs>
      </PageBody>
    </>
  );
}

function RoleBadges({ ids, roles }: { ids: string[]; roles: RoleView[] }) {
  return (
    <div className="flex flex-wrap gap-1">
      {ids.map((id) => (
        <Badge key={id} variant={id === "admin" ? "default" : "secondary"}>
          {roles.find((r) => r.id === id)?.name ?? id}
        </Badge>
      ))}
    </div>
  );
}

function MemberRow({
  org,
  member,
  isMe,
  roles,
  canAssign,
  canRemove,
}: {
  org: string;
  member: MemberView;
  isMe: boolean;
  roles: RoleView[];
  canAssign: boolean;
  canRemove: boolean;
}) {
  const queryClient = useQueryClient();
  const [confirmRemove, setConfirmRemove] = useState(false);
  const invalidate = () =>
    Promise.all([
      queryClient.invalidateQueries({ queryKey: ["members", org] }),
      queryClient.invalidateQueries({ queryKey: ["roles", org] }),
      queryClient.invalidateQueries({ queryKey: ["group", org] }),
    ]);
  const assign = useMutation({
    mutationFn: (next: string[]) =>
      assignRoles({ data: { org, member: member.did, roles: next } }),
    onSuccess: invalidate,
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't change roles",
        description: e.message,
      }),
  });
  const toggle = (role: string) =>
    assign.mutate(
      member.roles.includes(role)
        ? member.roles.filter((r) => r !== role)
        : [...member.roles, role],
    );
  const name = member.displayName || member.handle || member.did;
  return (
    <TableRow>
      <TableCell className="max-w-0 pl-5">
        <div className="flex min-w-0 items-center gap-3">
          <UserAvatar
            actor={{
              did: member.did,
              handle: member.handle ?? undefined,
              displayName: member.displayName ?? undefined,
              avatar: member.avatarUrl ?? undefined,
            }}
            size="sm"
          />
          <div className="min-w-0">
            <p className="truncate font-medium">
              {name}
              {isMe && <span className="text-muted-foreground"> (you)</span>}
            </p>
            {member.handle && (
              <p className="truncate text-xs text-muted-foreground">
                @{member.handle}
              </p>
            )}
          </div>
        </div>
      </TableCell>
      <TableCell>
        <RoleBadges ids={member.roles} roles={roles} />
      </TableCell>
      <TableCell className="hidden whitespace-nowrap text-muted-foreground md:table-cell">
        {member.updatedAt ? dateFormat.format(new Date(member.updatedAt)) : "—"}
      </TableCell>
      <TableCell className="pr-5 text-right">
        {(canAssign || canRemove) && (
          <DropdownMenu>
            <DropdownMenuTrigger
              render={
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={`Manage ${name}`}
                />
              }
            >
              <MoreVertical />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="min-w-48">
              {canAssign && (
                <DropdownMenuGroup>
                  <DropdownMenuLabel>Roles</DropdownMenuLabel>
                  {roles.map((r) => (
                    <DropdownMenuCheckboxItem
                      key={r.id}
                      checked={member.roles.includes(r.id)}
                      onCheckedChange={() => toggle(r.id)}
                    >
                      {r.name}
                    </DropdownMenuCheckboxItem>
                  ))}
                </DropdownMenuGroup>
              )}
              {canAssign && canRemove && <DropdownMenuSeparator />}
              {canRemove && (
                <DropdownMenuItem
                  variant="destructive"
                  onClick={() => setConfirmRemove(true)}
                >
                  <UserMinus />
                  Remove from group
                </DropdownMenuItem>
              )}
            </DropdownMenuContent>
          </DropdownMenu>
        )}
        {canRemove && (
          <RemoveMemberDialog
            org={org}
            member={member}
            name={name}
            open={confirmRemove}
            onOpenChange={setConfirmRemove}
            onRemoved={invalidate}
          />
        )}
      </TableCell>
    </TableRow>
  );
}

// RemoveMemberDialog confirms removing member from the group before it's
// done: they lose access to the group's spaces and need a new invite to
// come back.
function RemoveMemberDialog({
  org,
  member,
  name,
  open,
  onOpenChange,
  onRemoved,
}: {
  org: string;
  member: MemberView;
  name: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onRemoved: () => Promise<unknown>;
}) {
  const remove = useMutation({
    mutationFn: () => removeMember({ data: { org, member: member.did } }),
    onSuccess: async () => {
      await onRemoved();
      toast.add({ type: "success", title: `Removed ${name}` });
      onOpenChange(false);
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't remove member",
        description: e.message,
      }),
  });
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Remove {name}?</DialogTitle>
          <DialogDescription>
            They'll lose access to the group and its spaces. To come back,
            they'll need a new invite.
          </DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <DialogClose render={<Button type="button" variant="outline" />}>
            Cancel
          </DialogClose>
          <Button
            variant="destructive"
            disabled={remove.isPending}
            onClick={() => remove.mutate()}
          >
            Remove
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

// CopyLinkButton copies the link where people invited to org accept.
function CopyLinkButton({
  org,
  variant,
}: {
  org: string;
  variant: "ghost" | "default";
}) {
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(
        joinLink(window.location.origin, org),
      );
      toast.add({ type: "success", title: "Link copied" });
    } catch {
      toast.add({ type: "error", title: "Couldn't copy the link" });
    }
  };
  return (
    <Button
      type="button"
      variant={variant}
      size={variant === "ghost" ? "sm" : "default"}
      onClick={copy}
    >
      Copy link
    </Button>
  );
}

function RevokeButton({ org, id }: { org: string; id: string }) {
  const queryClient = useQueryClient();
  const revoke = useMutation({
    mutationFn: () => revokeInvite({ data: { org, id } }),
    onSuccess: () =>
      queryClient.invalidateQueries({ queryKey: ["groupInvites", org] }),
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't revoke invite",
        description: e.message,
      }),
  });
  return (
    <Button
      variant="ghost"
      size="sm"
      disabled={revoke.isPending}
      onClick={() => revoke.mutate()}
    >
      Revoke
    </Button>
  );
}

type InviteFormValues = { invitee: string };

// inviteeOf is the handle, DID or email to invite.
const inviteeOf = (v: InviteFormValues) => v.invitee.trim();

// InviteDialog invites someone, then shows the link to send them, since
// nothing is sent for the member. An invite carries no roles: they join with
// the group's default roles.
function InviteDialog({ org }: { org: string }) {
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
  // Who was just invited, as typed, once their link is ready to send.
  const [invited, setInvited] = useState<string>();
  const {
    control,
    handleSubmit,
    reset,
    setError,
    clearErrors,
    formState: { errors, isSubmitting, isValid },
  } = useForm<InviteFormValues>({
    mode: "onChange",
    defaultValues: { invitee: "" },
  });
  const invite = useMutation({
    mutationFn: (v: InviteFormValues) =>
      inviteMember({
        data: { org, invitee: inviteeOf(v) },
      }),
    onSuccess: async (_, v) => {
      await queryClient.invalidateQueries({ queryKey: ["groupInvites", org] });
      setInvited(inviteeOf(v));
    },
    onError: (e) => {
      setError("invitee", { type: "server", message: e.message });
      toast.add({
        type: "error",
        title: "Couldn't send invite",
        description: e.message,
      });
    },
  });
  return (
    <Dialog
      open={open}
      onOpenChange={(o) => {
        setOpen(o);
        if (o) return;
        reset();
        setInvited(undefined);
      }}
    >
      <DialogTrigger render={<Button />}>
        <MailPlus data-icon="inline-start" />
        Invite
      </DialogTrigger>
      <DialogContent>
        {invited ? (
          <InvitedStep org={org} who={invited} />
        ) : (
          <form
            className="flex flex-col gap-4"
            onSubmit={handleSubmit((v) =>
              invite.mutateAsync(v).catch(() => {}),
            )}
          >
            <DialogHeader>
              <DialogTitle>Invite someone</DialogTitle>
              <DialogDescription>
                They'll join as a member once they accept. You can give them
                other roles after.
              </DialogDescription>
            </DialogHeader>
            <Field>
              <FieldLabel htmlFor="invitee">Handle or email</FieldLabel>
              <Controller
                name="invitee"
                control={control}
                rules={{ validate: (v) => v.trim().length > 0 }}
                render={({ field }) => (
                  <HandleCombobox
                    id="invitee"
                    autoFocus
                    placeholder="Search by name or handle, or enter an email"
                    aria-invalid={!!errors.invitee || undefined}
                    identityResolverUrl={identityResolverUrl}
                    name={field.name}
                    ref={field.ref}
                    onBlur={field.onBlur}
                    value={field.value}
                    onValueChange={(v) => {
                      if (errors.invitee?.type === "server") {
                        clearErrors("invitee");
                      }
                      field.onChange(v);
                    }}
                  />
                )}
              />
              {errors.invitee?.message && (
                <FieldError>{errors.invitee.message}</FieldError>
              )}
            </Field>
            <DialogFooter>
              <DialogClose render={<Button type="button" variant="outline" />}>
                Cancel
              </DialogClose>
              <Button type="submit" disabled={!isValid || isSubmitting}>
                Send invite
              </Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  );
}

// InvitedStep shows the link to send someone who was just invited.
function InvitedStep({ org, who }: { org: string; who: string }) {
  return (
    <div className="flex flex-col gap-4">
      <DialogHeader>
        <DialogTitle className="break-words">Invited {who}</DialogTitle>
        <DialogDescription>Send them this link:</DialogDescription>
      </DialogHeader>
      <Input
        readOnly
        aria-label="Invite link"
        value={joinLink(window.location.origin, org)}
        onFocus={(e) => e.target.select()}
      />
      <DialogFooter>
        <DialogClose render={<Button type="button" variant="outline" />}>
          Done
        </DialogClose>
        <CopyLinkButton org={org} variant="default" />
      </DialogFooter>
    </div>
  );
}
