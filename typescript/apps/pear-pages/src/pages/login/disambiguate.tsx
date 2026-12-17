import { Head } from "@inertiajs/react";
import { Button, Field, FieldLabel, Input } from "internal/components/ui";

// OAuth disambiguation page. pear's authorization endpoint redirects here when
// an authorize request arrives without a handle. pear keeps the request
// itself, which the page names in its request prop; on submit we re-issue it
// to /oauth/authorize as request_uri, plus the entered handle, which lets
// pear resolve the account and route the login. It stays a native GET form:
// /oauth/authorize answers with redirects off-site.
export default function DisambiguatePage({ request }: { request: string }) {
  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <Head title="Sign in" />
      <h1 className="text-2xl font-semibold">Sign in</h1>
      <p className="text-sm text-muted-foreground">
        Enter your handle to continue.
      </p>
      <form action="/oauth/authorize">
        <input type="hidden" name="request_uri" value={request} />
        <fieldset className="flex flex-col gap-4">
          <Field>
            <FieldLabel htmlFor="disambiguation">Handle</FieldLabel>
            <Input
              id="disambiguation"
              placeholder="handle"
              autoFocus
              name="disambiguation"
              required
            />
          </Field>
          <Button type="submit">Continue</Button>
        </fieldset>
      </form>
    </div>
  );
}
