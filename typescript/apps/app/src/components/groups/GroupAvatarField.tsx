import { useMutation, useQueryClient } from "@tanstack/react-query";
import { OrgAvatar } from "internal";
import {
  Button,
  Field,
  FieldDescription,
  FieldLabel,
  toast,
} from "internal/components/ui";
import { ImageUp, Trash2 } from "lucide-react";
import { useRef } from "react";
import { AVATAR_MIME_TYPES, avatarProblem } from "@/lib/groupAvatar";
import { myGroupsQuery } from "@/lib/queries/groups";

// GroupAvatarField shows the group's avatar (its generated one when it has
// none) and, for a member whose roles may edit the group's profile, lets
// them upload a new one or remove it. The image is saved as soon as it's
// picked, apart from the profile form's Save.
export function GroupAvatarField({
  org,
  name,
  avatarUrl,
  canEdit,
}: {
  org: string;
  name: string | undefined;
  avatarUrl: string | null;
  canEdit: boolean;
}) {
  const queryClient = useQueryClient();
  const input = useRef<HTMLInputElement>(null);
  const refresh = () =>
    Promise.all([
      queryClient.invalidateQueries({ queryKey: ["group", org] }),
      queryClient.invalidateQueries({ queryKey: myGroupsQuery.queryKey }),
    ]);
  const onError = (title: string) => (e: Error) =>
    toast.add({ type: "error", title, description: e.message });

  const upload = useMutation({
    mutationFn: (file: File) =>
      avatarRequest("POST", org, { body: file, type: file.type }),
    onSuccess: async () => {
      await refresh();
      toast.add({ type: "success", title: "Updated the group's avatar" });
    },
    onError: onError("Couldn't update the avatar"),
  });
  const remove = useMutation({
    mutationFn: () => avatarRequest("DELETE", org),
    onSuccess: async () => {
      await refresh();
      toast.add({ type: "success", title: "Removed the group's avatar" });
    },
    onError: onError("Couldn't remove the avatar"),
  });
  const busy = upload.isPending || remove.isPending;

  const pick = (file: File | undefined) => {
    if (!file) return;
    const problem = avatarProblem(file);
    if (problem) {
      toast.add({
        type: "error",
        title: "Can't use that image",
        description: problem,
      });
      return;
    }
    upload.mutate(file);
  };

  return (
    <Field>
      <FieldLabel htmlFor="group-avatar">Avatar</FieldLabel>
      <div className="flex items-center gap-4">
        <OrgAvatar
          did={org}
          name={name}
          avatarUrl={avatarUrl ?? undefined}
          size="lg"
          className="size-16"
        />
        {canEdit && (
          <div className="flex flex-wrap gap-2">
            <Button
              type="button"
              variant="outline"
              disabled={busy}
              onClick={() => input.current?.click()}
            >
              <ImageUp data-icon="inline-start" />
              {upload.isPending
                ? "Uploading…"
                : avatarUrl
                  ? "Change image"
                  : "Upload image"}
            </Button>
            {avatarUrl && (
              <Button
                type="button"
                variant="ghost"
                disabled={busy}
                onClick={() => remove.mutate()}
              >
                <Trash2 data-icon="inline-start" />
                Remove
              </Button>
            )}
            <input
              ref={input}
              id="group-avatar"
              type="file"
              accept={AVATAR_MIME_TYPES.join(",")}
              className="hidden"
              onChange={(e) => {
                pick(e.target.files?.[0]);
                // So picking the same file again still uploads it.
                e.target.value = "";
              }}
            />
          </div>
        )}
      </div>
      {canEdit && (
        <FieldDescription>PNG, JPEG or WebP, at most 2 MB.</FieldDescription>
      )}
    </Field>
  );
}

// avatarRequest calls /api/group-avatar, failing with the server's message.
async function avatarRequest(
  method: "POST" | "DELETE",
  org: string,
  upload?: { body: Blob; type: string },
): Promise<void> {
  const res = await fetch(`/api/group-avatar?${new URLSearchParams({ org })}`, {
    method,
    body: upload?.body,
    headers: upload ? { "content-type": upload.type } : undefined,
  });
  if (res.ok) return;
  let message = `Request failed (${res.status})`;
  try {
    const body = (await res.json()) as { error?: string };
    if (body.error) message = body.error;
  } catch {
    // Not JSON; keep the generic message.
  }
  throw new Error(message);
}
