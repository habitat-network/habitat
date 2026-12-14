import {
  Badge,
  Button,
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldLabel,
  FieldLegend,
  FieldSet,
  Input,
  RadioGroup,
  RadioGroupItem,
  Textarea,
} from "internal/components/ui";
import { pageTitle } from "@/components/Brand";
import { createFileRoute } from "@tanstack/react-router";
import { useState, type FormEvent } from "react";

// How people get into the org: each one invited, or anyone with an email at
// the creator's domain.
type SignIn = "invited" | "domain";

type FormField = "handle" | "email" | "signIn" | "form";
type FormError = { field: FormField; message: string };

// What pear's error names mean to the person filling in the form.
const ERRORS: Record<string, FormError> = {
  HandleTaken: {
    field: "handle",
    message: "That handle is taken. Try another one.",
  },
  InvalidEmail: { field: "email", message: "Enter a valid email address." },
  DomainTaken: {
    field: "signIn",
    message: "That domain already has an organization.",
  },
  PublicDomain: {
    field: "signIn",
    message: "That's a public email provider. Choose Any gmail instead.",
  },
};

const UNKNOWN_ERROR: FormError = {
  field: "form",
  message: "Couldn't create the organization. Try again.",
};

// Experimental create-organization page, for people without an AT Protocol
// account. Unlike create-group it isn't part of an app's sign-in: the creator
// opens it directly, and signs in with Google afterwards. Nothing links here.
export const Route = createFileRoute("/login/create-group-exp")({
  head: () => pageTitle("Create an organization"),
  component: CreateOrgPage,
});

// createOrg asks pear for the org, returning what went wrong, if anything.
async function createOrg(input: {
  handle: string;
  displayName: string;
  description: string;
  creatorEmail: string;
  domain?: string;
}): Promise<FormError | undefined> {
  try {
    const res = await fetch("/xrpc/network.habitat.emaildomain.createOrg", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(input),
    });
    if (res.ok) return undefined;
    const { error } = (await res.json()) as { error?: string };
    return ERRORS[error ?? ""] ?? UNKNOWN_ERROR;
  } catch {
    return UNKNOWN_ERROR;
  }
}

function CreateOrgPage() {
  const [name, setName] = useState("");
  const [handle, setHandle] = useState("");
  const [description, setDescription] = useState("");
  const [email, setEmail] = useState("");
  const [signIn, setSignIn] = useState<SignIn>("invited");
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<FormError>();
  const [created, setCreated] = useState(false);

  const domain = email.includes("@")
    ? email.slice(email.lastIndexOf("@") + 1).trim()
    : "";
  const errorFor = (field: FormField) =>
    error?.field === field ? [error] : undefined;

  const submit = async (event: FormEvent) => {
    event.preventDefault();
    setSubmitting(true);
    setError(undefined);
    const failure = await createOrg({
      handle: handle.trim().toLowerCase(),
      displayName: name.trim(),
      description: description.trim(),
      creatorEmail: email.trim(),
      ...(signIn === "domain" && { domain }),
    });
    setSubmitting(false);
    setError(failure);
    setCreated(!failure);
  };

  if (created) {
    return (
      <div className="flex w-full max-w-md flex-col gap-4" role="status">
        <h1 className="text-2xl font-semibold">{name.trim()} is ready.</h1>
        <p className="text-sm text-muted-foreground">
          Sign in at{" "}
          <a
            href="https://app.habitat.network/login"
            className="underline underline-offset-2 hover:text-foreground"
          >
            app.habitat.network
          </a>{" "}
          with {email.trim()} to connect it and invite people.
        </p>
      </div>
    );
  }

  return (
    <div className="flex w-full max-w-md flex-col gap-4">
      <div className="flex items-center gap-2">
        <h1 className="text-2xl font-semibold">Create an organization</h1>
        <Badge variant="secondary">Experimental</Badge>
      </div>
      <form className="flex flex-col gap-4" onSubmit={submit}>
        <Field>
          <FieldLabel htmlFor="displayName">Organization name</FieldLabel>
          <Input
            id="displayName"
            required
            autoFocus
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
        </Field>
        <Field data-invalid={!!errorFor("handle")}>
          <FieldLabel htmlFor="handle">Handle</FieldLabel>
          <Input
            id="handle"
            required
            pattern="[a-zA-Z0-9]([a-zA-Z0-9\-]{0,61}[a-zA-Z0-9])?"
            title="Letters, digits and dashes"
            value={handle}
            onChange={(e) => setHandle(e.target.value)}
            aria-invalid={!!errorFor("handle")}
          />
          <FieldError errors={errorFor("handle")} />
          <FieldDescription>
            Letters, digits and dashes. This shows up as{" "}
            <span className="inline-block break-all">
              {handle.trim().toLowerCase() || "my-org"}.id.habitat.network
            </span>
          </FieldDescription>
        </Field>
        <Field>
          <FieldLabel htmlFor="description">Description</FieldLabel>
          <Textarea
            id="description"
            value={description}
            onChange={(e) => setDescription(e.target.value)}
          />
        </Field>
        <Field data-invalid={!!errorFor("email")}>
          <FieldLabel htmlFor="email">Your email</FieldLabel>
          <Input
            id="email"
            type="email"
            required
            autoComplete="email"
            value={email}
            onChange={(e) => setEmail(e.target.value)}
            aria-invalid={!!errorFor("email")}
          />
          <FieldError errors={errorFor("email")} />
          <FieldDescription>You'll be the admin.</FieldDescription>
        </Field>
        <FieldSet data-invalid={!!errorFor("signIn")}>
          <FieldLegend variant="label">How do people sign in?</FieldLegend>
          <RadioGroup
            value={signIn}
            onValueChange={(value: SignIn) => setSignIn(value)}
            aria-label="How do people sign in?"
          >
            <Field orientation="horizontal">
              <RadioGroupItem value="invited" id="signIn-invited" />
              <FieldContent>
                <FieldLabel htmlFor="signIn-invited">Any gmail</FieldLabel>
                <FieldDescription>You invite each person.</FieldDescription>
              </FieldContent>
            </Field>
            <Field orientation="horizontal">
              <RadioGroupItem value="domain" id="signIn-domain" />
              <FieldContent>
                <FieldLabel htmlFor="signIn-domain">
                  Emails at my domain
                </FieldLabel>
                <FieldDescription>
                  Anyone @{domain || "your-domain.com"} can join.
                </FieldDescription>
              </FieldContent>
            </Field>
          </RadioGroup>
          <FieldError errors={errorFor("signIn")} />
        </FieldSet>
        <p className="text-sm text-muted-foreground">
          Only emails on a Google account (Gmail or Google Workspace) can be
          added at this time.
        </p>
        <FieldError errors={errorFor("form")} />
        <Button type="submit" disabled={submitting}>
          {submitting ? "Creating..." : "Create organization"}
        </Button>
      </form>
    </div>
  );
}
