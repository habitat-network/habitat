import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { createFileRoute, useNavigate } from "@tanstack/react-router";
import {
  describePermission,
  PERMISSION_PRESETS,
  PermissionSet,
  permissionError,
  sameScope,
} from "internal/atgrp";
import { z } from "zod";
import {
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  Combobox,
  ComboboxChip,
  ComboboxChips,
  ComboboxChipsInput,
  ComboboxContent,
  ComboboxEmpty,
  ComboboxInput,
  ComboboxItem,
  ComboboxList,
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
  Field,
  FieldDescription,
  FieldLabel,
  Input,
  Textarea,
  Tooltip,
  TooltipContent,
  TooltipTrigger,
  toast,
  useComboboxAnchor,
} from "internal/components/ui";
import { Info, Plus, Shield, Trash2, TriangleAlert, X } from "lucide-react";
import { useState } from "react";
import { useForm } from "react-hook-form";
import { EmptyState, PageHeader } from "@/components/shell/PageHeader";
import { cn } from "@/lib/cn";
import { groupQuery } from "@/lib/queries/groups";
import { rolesQuery } from "@/lib/queries/members";
import { deleteRole, putRole, type RolesPayload } from "@/server/fns/manage";

// Roles & access: the group's roles, the permissions each grants (OAuth
// scope strings, shown as written with a plain-language reading) and which
// roles each may hand out. Edits are kept as a draft across roles; a save
// rewrites the roles that changed.

export const Route = createFileRoute("/_member/g/$org/roles")({
  validateSearch: z.object({ role: z.string().optional() }),
  loader: ({ context, params }) =>
    Promise.all([
      context.queryClient.ensureQueryData(groupQuery({ org: params.org })),
      context.queryClient.ensureQueryData(rolesQuery({ org: params.org })),
    ]),
  component: RolesPage,
});

type Role = RolesPayload["roles"][number];

interface RoleDraft {
  permissions: string[];
  // Role ids, or "*" for every role (including ones made later).
  canAssign: string[];
}

// Draft holds the roles edited since the last save, by role id.
type Draft = Record<string, RoleDraft>;

const ANY_ROLE = "*";

const sameList = (a: readonly string[], b: readonly string[]) =>
  a.length === b.length && a.every((x) => b.includes(x));

// changedRoles is each role the draft changes, with what it now holds.
function changedRoles(roles: Role[], draft: Draft) {
  return roles.flatMap((role) => {
    const d = draft[role.id];
    if (
      !d ||
      (sameList(d.permissions, role.permissions) &&
        sameList(d.canAssign, role.canAssign))
    ) {
      return [];
    }
    return [{ role, ...d }];
  });
}

// Mine is what the signed-in member's own roles let them hand out. pear
// refuses a role write that adds a permission their roles don't cover, or
// touches a role (or canAssign entry) outside their canAssign union.
interface Mine {
  permissions: PermissionSet;
  canAssign: (entry: string) => boolean;
}

function mine(org: string, roles: Role[], myRoles: string[]): Mine {
  const held = roles.filter((r) => myRoles.includes(r.id));
  const union = new Set(held.flatMap((r) => r.canAssign));
  return {
    permissions: PermissionSet.parse(
      org,
      held.flatMap((r) => r.permissions),
    ),
    canAssign: (entry) => union.has(ANY_ROLE) || union.has(entry),
  };
}

function RolesPage() {
  const { org } = Route.useParams();
  const search = Route.useSearch();
  const navigate = useNavigate({ from: Route.fullPath });
  const queryClient = useQueryClient();
  const { data: group } = useSuspenseQuery(groupQuery({ org }));
  const { data } = useSuspenseQuery(rolesQuery({ org }));
  const canConfigure = group.can.editRoles;
  const roles = data.roles;
  const me = mine(org, roles, group.myRoles);
  const selectedId = search.role ?? roles[0]?.id;
  const selected = roles.find((r) => r.id === selectedId) ?? null;

  // The draft restarts whenever a fresh copy of the roles loads.
  const [edit, setEdit] = useState<{ from: RolesPayload; draft: Draft } | null>(
    null,
  );
  const draft = edit?.from === data ? edit.draft : {};
  const current = (r: Role): RoleDraft =>
    draft[r.id] ?? { permissions: r.permissions, canAssign: r.canAssign };
  const update = (r: Role, f: (d: RoleDraft) => RoleDraft) =>
    setEdit({ from: data, draft: { ...draft, [r.id]: f(current(r)) } });
  const changes = changedRoles(roles, draft);

  const save = useMutation({
    mutationFn: async () => {
      for (const u of changes) {
        await putRole({
          data: {
            org,
            role: u.role.id,
            name: u.role.name,
            description: u.role.description ?? undefined,
            permissions: u.permissions,
            canAssign: u.canAssign,
          },
        });
      }
    },
    onSuccess: async () => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ["roles", org] }),
        queryClient.invalidateQueries({ queryKey: ["group", org] }),
      ]);
      toast.add({ type: "success", title: "Roles saved" });
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't save roles",
        description: e.message,
      }),
  });
  const remove = useMutation({
    mutationFn: (role: string) => deleteRole({ data: { org, role } }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ["roles", org] });
      await navigate({ search: {} });
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't delete role",
        description: e.message,
      }),
  });

  const editable = !!selected && canConfigure && me.canAssign(selected.id);
  const selectedDraft = selected ? current(selected) : null;
  const changed = new Set(changes.map((c) => c.role.id));

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <PageHeader
        title="Roles & access"
        description="Choose what each role can do as the group, and which roles its members can give out."
      >
        {canConfigure && <RoleDialog org={org} />}
      </PageHeader>
      <div className="flex min-h-0 flex-1">
        <nav className="flex w-64 shrink-0 flex-col gap-1 border-r p-3">
          {roles.map((r) => (
            <button
              key={r.id}
              type="button"
              onClick={() => navigate({ search: { role: r.id } })}
              className={cn(
                "flex flex-col rounded-lg px-3 py-2 text-left",
                r.id === selectedId ? "bg-muted" : "hover:bg-muted/60",
              )}
            >
              <span className="flex items-center gap-2 text-sm font-medium">
                {r.name}
                {changed.has(r.id) && (
                  <span
                    className="size-1.5 rounded-full bg-primary"
                    title="Unsaved changes"
                  />
                )}
                <span className="ml-auto text-xs font-normal text-muted-foreground tabular-nums">
                  {r.memberCount}
                </span>
              </span>
              {r.description && (
                <span className="line-clamp-1 text-xs text-muted-foreground">
                  {r.description}
                </span>
              )}
            </button>
          ))}
        </nav>
        <div className="min-w-0 flex-1 overflow-y-auto p-6">
          {!selected || !selectedDraft ? (
            <EmptyState icon={<Shield />} title="No roles yet" />
          ) : (
            <div className="mx-auto flex max-w-3xl flex-col gap-6">
              <div className="flex items-start gap-3">
                <div className="flex-1">
                  <h2 className="text-xl font-semibold">{selected.name}</h2>
                  <p className="text-sm text-muted-foreground">
                    {selected.description ?? `Role id: ${selected.id}`} ·{" "}
                    {selected.memberCount === 1
                      ? "1 member"
                      : `${selected.memberCount} members`}
                  </p>
                </div>
                {editable && (
                  <>
                    <RoleDialog key={selected.id} org={org} role={selected} />
                    {selected.id !== "admin" && selected.id !== "member" && (
                      <Button
                        variant="destructive"
                        size="icon"
                        aria-label={`Delete ${selected.name}`}
                        onClick={() => remove.mutate(selected.id)}
                      >
                        <Trash2 />
                      </Button>
                    )}
                  </>
                )}
              </div>

              {canConfigure && !editable && (
                <p className="rounded-lg bg-muted px-3 py-2 text-sm text-muted-foreground">
                  Your roles can't assign {selected.name}, so you can see what
                  it grants but not change it.
                </p>
              )}

              <Card>
                <CardHeader>
                  <CardTitle>Permissions</CardTitle>
                  <CardDescription>
                    What members with {selected.name} can do when they act as
                    the group. Each permission is an OAuth scope; hover the{" "}
                    <Info className="inline size-3.5 align-[-2px]" /> icon to
                    see it.
                  </CardDescription>
                </CardHeader>
                <CardContent className="flex flex-col gap-4">
                  {selectedDraft.permissions.length === 0 ? (
                    <p className="rounded-lg border border-dashed px-3 py-4 text-center text-sm text-muted-foreground">
                      {selected.name} doesn't grant any permissions yet. Members
                      with it can still use the group, but can't manage it.
                    </p>
                  ) : (
                    <ul className="flex flex-col divide-y rounded-lg border">
                      {selectedDraft.permissions.map((scope) => (
                        <PermissionRow
                          key={scope}
                          scope={scope}
                          onRemove={
                            editable
                              ? () =>
                                  update(selected, (d) => ({
                                    ...d,
                                    permissions: d.permissions.filter(
                                      (p) => p !== scope,
                                    ),
                                  }))
                              : undefined
                          }
                        />
                      ))}
                    </ul>
                  )}
                  {editable && (
                    <AddPermission
                      org={org}
                      existing={selectedDraft.permissions}
                      held={me.permissions}
                      onAdd={(scope) =>
                        update(selected, (d) => ({
                          ...d,
                          permissions: [...d.permissions, scope],
                        }))
                      }
                    />
                  )}
                </CardContent>
              </Card>

              <Card>
                <CardHeader>
                  <CardTitle>Can assign</CardTitle>
                  <CardDescription>
                    Roles that members with {selected.name} can give to or take
                    away from other members. They also need a permission to
                    manage members, such as Group members.
                  </CardDescription>
                </CardHeader>
                <CardContent>
                  <AssignableRoles
                    roles={roles}
                    value={selectedDraft.canAssign}
                    disabled={!editable}
                    mayGive={me.canAssign}
                    onChange={(canAssign) =>
                      update(selected, (d) => ({ ...d, canAssign }))
                    }
                  />
                </CardContent>
              </Card>

              {canConfigure && (
                <div className="flex items-center justify-end gap-2">
                  {changes.length > 0 && (
                    <span className="mr-auto text-sm text-muted-foreground">
                      {changes.length === 1
                        ? `Unsaved changes to ${changes[0]!.role.name}`
                        : `Unsaved changes to ${changes.length} roles`}
                    </span>
                  )}
                  <Button
                    variant="outline"
                    disabled={changes.length === 0}
                    onClick={() => setEdit(null)}
                  >
                    Discard changes
                  </Button>
                  <Button
                    disabled={changes.length === 0 || save.isPending}
                    onClick={() => save.mutate()}
                  >
                    Save changes
                  </Button>
                </div>
              )}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

// PermissionRow is one of a role's permissions: what it allows in plain
// words, and the scope it's written as behind an info icon.
function PermissionRow({
  scope,
  onRemove,
}: {
  scope: string;
  onRemove?: () => void;
}) {
  const d = describePermission(scope);
  return (
    <li className="flex items-start gap-3 px-4 py-3">
      <div className="min-w-0 flex-1">
        <p className="flex items-center gap-1.5 text-sm font-medium">
          {d.error && (
            <TriangleAlert className="size-4 shrink-0 text-destructive" />
          )}
          <span className="truncate">{d.title}</span>
          <Tooltip>
            <TooltipTrigger
              render={
                <button
                  type="button"
                  className="shrink-0 rounded-full text-muted-foreground hover:text-foreground focus-visible:outline-2 focus-visible:outline-ring"
                  aria-label={`Scope for ${d.title}`}
                />
              }
            >
              <Info className="size-3.5" />
            </TooltipTrigger>
            <TooltipContent
              side="right"
              className="max-w-md flex-col items-start gap-1 py-2"
            >
              <ScopeDetails scope={scope} />
            </TooltipContent>
          </Tooltip>
        </p>
        <p className="text-xs text-muted-foreground">{d.detail}</p>
      </div>
      {onRemove && (
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label={`Remove ${d.title}`}
          onClick={onRemove}
        >
          <X />
        </Button>
      )}
    </li>
  );
}

// ScopeDetails is the scope a permission is written as, what a permission
// set expands to, and why Habitat can't use it when it can't.
function ScopeDetails({ scope }: { scope: string }) {
  const d = describePermission(scope);
  return (
    <>
      <span className="font-medium">Scope</span>
      <code className="font-mono break-all">{scope}</code>
      {d.expandsTo.length > 0 && (
        <>
          <span className="mt-1 font-medium">Includes</span>
          <ul className="flex flex-col gap-0.5">
            {d.expandsTo.map((s) => (
              <li key={s}>
                <code className="font-mono break-all">{s}</code>
              </li>
            ))}
          </ul>
        </>
      )}
      {d.error && (
        <span className="mt-1">
          Habitat ignores this permission: {d.error}.
        </span>
      )}
    </>
  );
}

interface PermissionOption {
  scope: string;
  title: string;
  detail: string;
  custom: boolean;
  // Why it can't be added, if it can't.
  blocked: string | null;
}

// AddPermission picks a permission to add to a role: one of the standard
// ones, or any scope typed in. It only adds what the member's own roles
// already cover, as pear requires.
function AddPermission({
  org,
  existing,
  held,
  onAdd,
}: {
  org: string;
  existing: string[];
  held: PermissionSet;
  onAdd: (scope: string) => void;
}) {
  const [query, setQuery] = useState("");
  const q = query.trim();
  const blocked = (scope: string) =>
    held.allowsScope(org, scope)
      ? null
      : "Your own roles don't grant all of this, so you can't give it.";
  const needle = q.toLowerCase();
  const options: PermissionOption[] = PERMISSION_PRESETS.filter(
    (p) =>
      !existing.some((e) => sameScope(e, p.scope)) &&
      (!needle ||
        `${p.title} ${p.detail} ${p.scope}`.toLowerCase().includes(needle)),
  ).map((p) => ({ ...p, custom: false, blocked: blocked(p.scope) }));
  const known = [...existing, ...PERMISSION_PRESETS.map((p) => p.scope)];
  if (q && !known.some((s) => sameScope(s, q))) {
    const error = permissionError(q);
    options.push({
      scope: q,
      title: "Add a custom scope",
      detail: q,
      custom: true,
      blocked: error ? `Not a scope Habitat can use: ${error}.` : blocked(q),
    });
  }
  return (
    <Combobox
      items={options}
      filter={null}
      value={null}
      inputValue={query}
      onInputValueChange={(v, { reason }) => {
        if (reason === "input-change") setQuery(v);
      }}
      onValueChange={(o: PermissionOption | null) => {
        if (!o || o.blocked) return;
        onAdd(o.scope);
        setQuery("");
      }}
      itemToStringLabel={(o: PermissionOption) => o.title}
    >
      <ComboboxInput
        className="w-full"
        placeholder="Add a permission, or type a scope like space:com.example.doc"
        aria-label="Add a permission"
      />
      <ComboboxContent>
        <ComboboxEmpty>
          This role has every standard permission. Type a scope to add another.
        </ComboboxEmpty>
        <ComboboxList>
          {(o: PermissionOption) => (
            <ComboboxItem key={o.scope} value={o} disabled={!!o.blocked}>
              {o.custom ? (
                <Plus className="mt-0.5 self-start" />
              ) : (
                <Shield className="mt-0.5 self-start" />
              )}
              <span className="flex min-w-0 flex-col">
                <span className="font-medium">{o.title}</span>
                <span
                  className={cn(
                    "text-xs text-muted-foreground",
                    o.custom && "font-mono break-all",
                  )}
                >
                  {o.detail}
                </span>
                {o.blocked && (
                  <span className="text-xs text-destructive">{o.blocked}</span>
                )}
              </span>
            </ComboboxItem>
          )}
        </ComboboxList>
      </ComboboxContent>
    </Combobox>
  );
}

// AssignableRoles edits a role's canAssign list: role ids, or "*" for any
// role, including ones made later. The member can only add entries their
// own roles may assign.
function AssignableRoles({
  roles,
  value,
  disabled,
  mayGive,
  onChange,
}: {
  roles: Role[];
  value: string[];
  disabled: boolean;
  mayGive: (entry: string) => boolean;
  onChange: (next: string[]) => void;
}) {
  const anchor = useComboboxAnchor();
  const items = [ANY_ROLE, ...roles.map((r) => r.id)];
  const label = (id: string) =>
    id === ANY_ROLE ? "Any role" : (roles.find((r) => r.id === id)?.name ?? id);
  // "Any role" already covers every role, so picking it replaces the
  // others, and picking a role drops it.
  const normalize = (next: string[]) => {
    if (next.includes(ANY_ROLE) && !value.includes(ANY_ROLE)) {
      return [ANY_ROLE];
    }
    return next.length > 1 ? next.filter((x) => x !== ANY_ROLE) : next;
  };
  return (
    <Combobox
      multiple
      items={items}
      value={value}
      onValueChange={(next: string[]) => onChange(normalize(next))}
      itemToStringLabel={label}
      disabled={disabled}
    >
      <ComboboxChips ref={anchor}>
        {value.map((id) => (
          <ComboboxChip key={id} showRemove={!disabled}>
            {label(id)}
          </ComboboxChip>
        ))}
        {!disabled && (
          <ComboboxChipsInput
            placeholder={value.length === 0 ? "Pick roles…" : ""}
            aria-label="Roles this role can assign"
          />
        )}
        {disabled && value.length === 0 && (
          <span className="px-1 text-muted-foreground">No roles</span>
        )}
      </ComboboxChips>
      <ComboboxContent anchor={anchor}>
        <ComboboxEmpty>No matching roles.</ComboboxEmpty>
        <ComboboxList>
          {(id: string) => (
            <ComboboxItem
              key={id}
              value={id}
              disabled={!value.includes(id) && !mayGive(id)}
            >
              <span className="flex flex-col">
                <span>{label(id)}</span>
                {id === ANY_ROLE && (
                  <span className="text-xs text-muted-foreground">
                    Every role, including ones made later
                  </span>
                )}
              </span>
            </ComboboxItem>
          )}
        </ComboboxList>
      </ComboboxContent>
    </Combobox>
  );
}

type RoleFormValues = { id: string; name: string; description: string };

// RoleDialog creates a role, or renames one.
function RoleDialog({
  org,
  role,
}: {
  org: string;
  role?: { id: string; name: string; description: string | null };
}) {
  const queryClient = useQueryClient();
  const navigate = useNavigate({ from: Route.fullPath });
  const [open, setOpen] = useState(false);
  const defaults: RoleFormValues = {
    id: role?.id ?? "",
    name: role?.name ?? "",
    description: role?.description ?? "",
  };
  const {
    register,
    handleSubmit,
    reset,
    setValue,
    formState: { isValid },
  } = useForm<RoleFormValues>({ mode: "onChange", defaultValues: defaults });
  // This component stays mounted while the selected role changes, so
  // re-seed the form every time the dialog opens. Otherwise Edit shows
  // whichever role was selected first.
  const handleOpenChange = (next: boolean) => {
    if (next) reset(defaults);
    setOpen(next);
  };
  const save = useMutation({
    mutationFn: ({ id, name, description }: RoleFormValues) =>
      putRole({ data: { org, role: id, name, description } }),
    onSuccess: async (_, { id }) => {
      await queryClient.invalidateQueries({ queryKey: ["roles", org] });
      setOpen(false);
      if (!role) await navigate({ search: { role: id } });
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't save role",
        description: e.message,
      }),
  });
  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogTrigger render={<Button variant={role ? "outline" : "default"} />}>
        {role ? (
          "Edit"
        ) : (
          <>
            <Plus data-icon="inline-start" />
            New role
          </>
        )}
      </DialogTrigger>
      <DialogContent>
        <form
          className="flex flex-col gap-4"
          onSubmit={handleSubmit((v) => save.mutate(v))}
        >
          <DialogHeader>
            <DialogTitle>{role ? `Edit ${role.name}` : "New role"}</DialogTitle>
            <DialogDescription>
              {role
                ? "Change how this role is named and described to members."
                : "Name the role, then choose what it can do on this page."}
            </DialogDescription>
          </DialogHeader>
          <Field>
            <FieldLabel htmlFor="role-name">Name</FieldLabel>
            <Input
              id="role-name"
              {...register("name", {
                onChange: (e) => {
                  if (!role)
                    setValue(
                      "id",
                      e.target.value
                        .toLowerCase()
                        .replace(/[^a-z]+/g, "-")
                        .replace(/^-+|-+$/g, ""),
                      { shouldValidate: true },
                    );
                },
              })}
            />
          </Field>
          {!role && (
            <Field>
              <FieldLabel htmlFor="role-id">Id</FieldLabel>
              <Input id="role-id" {...register("id", { required: true })} />
              <FieldDescription>
                Records refer to the role by this id, so it can't change later.
                At least 3 lowercase letters or dashes.
              </FieldDescription>
            </Field>
          )}
          <Field>
            <FieldLabel htmlFor="role-description">Description</FieldLabel>
            <Textarea id="role-description" {...register("description")} />
          </Field>
          <DialogFooter>
            <DialogClose render={<Button type="button" variant="outline" />}>
              Cancel
            </DialogClose>
            <Button type="submit" disabled={!isValid || save.isPending}>
              Save
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
