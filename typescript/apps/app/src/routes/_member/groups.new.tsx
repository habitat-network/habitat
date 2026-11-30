import { useMutation } from "@tanstack/react-query";
import { createFileRoute } from "@tanstack/react-router";
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
  Field,
  FieldDescription,
  FieldLabel,
  toast,
} from "internal/components/ui";
import { PageBody, PageHeader } from "@/components/shell/PageHeader";
import { startCreateGroup } from "@/server/fns/auth";

// Create a group. Habitat asks for its name and handle, has the member sign
// in, and creates it with them as its admin; the app then holds the group's
// own session, so it's connected from the start.

export const Route = createFileRoute("/_member/groups/new")({
  component: CreateGroupPage,
});

function CreateGroupPage() {
  const create = useMutation({
    mutationFn: () => startCreateGroup(),
    onSuccess: ({ redirectUrl }) => {
      window.location.href = redirectUrl;
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't create the group",
        description: e.message,
      }),
  });

  return (
    <>
      <PageHeader title="Create a group" />
      <PageBody className="max-w-2xl">
        <Card>
          <CardHeader>
            <CardTitle>New group</CardTitle>
            <CardDescription>
              A group owns its own data: its docs, files, roles and members.
              You'll be its admin. Habitat asks for the group's name and handle
              next, and for you to sign in.
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-5">
            <Field>
              <FieldLabel>Starter roles</FieldLabel>
              <div className="flex gap-2">
                <Badge>Admin</Badge>
                <Badge variant="secondary">Member</Badge>
              </div>
              <FieldDescription>
                Every group starts with these. Add more under Roles & access.
              </FieldDescription>
            </Field>
          </CardContent>
          <CardFooter className="justify-end">
            <Button onClick={() => create.mutate()} disabled={create.isPending}>
              Create group
            </Button>
          </CardFooter>
        </Card>
      </PageBody>
    </>
  );
}
