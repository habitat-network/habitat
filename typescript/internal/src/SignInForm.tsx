import { useEffect } from "react";
import { useForm } from "react-hook-form";
import { CircleQuestionMarkIcon } from "lucide-react";
import { useMutation } from "@tanstack/react-query";
import {
  Button,
  Card,
  CardContent,
  FieldError,
  FieldSet,
  Input,
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "./components/ui";
import { Field, FieldGroup, FieldLabel } from "./components/ui/field";
import { truthy } from "./utils/arrays";
import { readRememberedLogin } from "./rememberedLogin";

// Shown when a work email's domain isn't mapped to any org, so there's no
// identity to sign in as. Callers map their own "not found" failure to it.
export const EMAIL_DOMAIN_NOT_FOUND_MESSAGE =
  "Your email's domain isn't set up for Habitat sign-in. Ask your organization's admin, or sign in with your ATProto handle.";

interface SignInFormData {
  loginHint: string;
}

interface SignInFormProps {
  // Starts sign-in for a handle or work email; a thrown error's message is
  // shown under the input. The server routes a handle to the user's PDS and a
  // work email to its email domain's login provider.
  onSubmit: (loginHint: string) => Promise<void>;
  serverError?: string;
  defaultHandle?: string;
  orgLoginUrl?: string;
}

export default function SignInForm({
  onSubmit,
  serverError,
  defaultHandle,
  orgLoginUrl,
}: SignInFormProps) {
  const {
    register,
    handleSubmit,
    getValues,
    setValue,
    formState: { errors },
  } = useForm<SignInFormData>();
  // Fall back to whoever last signed in through pear on this domain, so a
  // returning user only has to press Sign In.
  // Read after mount rather than during render: apps like chalk render this
  // form on the server, where there is no document.cookie.
  useEffect(() => {
    if (defaultHandle || getValues("loginHint")) {
      return;
    }
    const remembered = readRememberedLogin();
    const hint = remembered?.handle ?? remembered?.did;
    if (hint) {
      setValue("loginHint", hint);
    }
  }, [defaultHandle, getValues, setValue]);
  const {
    mutate: login,
    isPending,
    error,
  } = useMutation({
    async mutationFn({ loginHint }: SignInFormData) {
      await onSubmit(loginHint.trim());
    },
  });
  return (
    <div className="flex items-center justify-center py-32">
      <Card className="w-full max-w-sm">
        <CardContent>
          <form onSubmit={handleSubmit((data) => login(data))}>
            <FieldSet>
              <FieldGroup>
                <Field>
                  <div className="flex items-center gap-1.5">
                    <FieldLabel>Work email or AT Protocol handle</FieldLabel>
                    <Tooltip>
                      <TooltipTrigger
                        type="button"
                        aria-label="What's atproto?"
                        className="cursor-help text-muted-foreground hover:text-foreground"
                      >
                        <CircleQuestionMarkIcon className="size-3.5" />
                      </TooltipTrigger>
                      <TooltipContent side="top">
                        AT Protocol is an internet standard for making data
                        interoperable. We implement it to store data in open
                        formats and make Habitat compatible with other apps.
                      </TooltipContent>
                    </Tooltip>
                  </div>
                  <Input
                    {...register("loginHint", {
                      required: "Handle or email is required",
                    })}
                    defaultValue={defaultHandle}
                    placeholder="you@company.com or alice.bsky.social"
                  />
                  <FieldError
                    errors={[
                      error,
                      { message: serverError },
                      errors.loginHint,
                    ].filter(truthy)}
                  />
                </Field>
                <Field>
                  <Button loading={isPending} type="submit" className="w-full">
                    Sign In
                  </Button>
                </Field>
              </FieldGroup>
            </FieldSet>
          </form>
          {orgLoginUrl && (
            <Button
              variant="link"
              className="mt-6"
              size="sm"
              render={<a href={orgLoginUrl} />}
            >
              Add this app to your organization
            </Button>
          )}
        </CardContent>
      </Card>
    </div>
  );
}
