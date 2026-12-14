import { useDebounce } from "@uidotdev/usehooks";
import { useQuery } from "@tanstack/react-query";
import type { ComponentProps } from "react";
import {
  Combobox,
  ComboboxContent,
  ComboboxInput,
  ComboboxItem,
  ComboboxList,
} from "./ui/combobox";
import { Spinner } from "./ui/spinner";
import { UserAvatar } from "./UserAvatar";
import { type Actor, actorLabel } from "../types/Actor";
import { searchActorsTypeahead } from "../bskyPublicApi";

const DEBOUNCE_MS = 250;

type HandleComboboxProps = {
  // The text in the input: whatever was typed, or the handle of a picked
  // suggestion (its DID when it has no handle).
  value: string;
  onValueChange: (value: string) => void;
  // Origin of the Habitat server that resolves whole handles bsky doesn't
  // know (see searchActorsTypeahead).
  identityResolverUrl?: string;
} & Omit<
  ComponentProps<typeof ComboboxInput>,
  "value" | "onChange" | "defaultValue"
>;

// actorValue is what picking an actor puts in the input.
const actorValue = (a: Actor) => a.handle ?? a.did;

// looksComplete is whether q reads as a whole handle or DID, which needs no
// suggestion to be invited.
const looksComplete = (q: string) =>
  q.startsWith("did:") || /^[^.\s]+(\.[^.\s]+)+$/.test(q);

// looksLikeEmail is whether q reads as an email rather than a handle, which
// may be typed with a leading @.
const looksLikeEmail = (q: string) =>
  q.indexOf("@") > 0 && !q.startsWith("did:");

// HandleCombobox is a handle input that suggests accounts from bsky's
// actor typeahead as you type. It stays a plain text field: a handle or DID
// typed in full works without picking a suggestion, and so does an email,
// which is never sent to bsky.
export function HandleCombobox({
  value,
  onValueChange,
  identityResolverUrl,
  ...inputProps
}: HandleComboboxProps) {
  const query = value.trim();
  const debounced = useDebounce(query, DEBOUNCE_MS);
  const isEmail = looksLikeEmail(query);
  const {
    data: suggestions = [],
    isFetching,
    isError,
  } = useQuery<Actor[]>({
    queryKey: ["actorSearch", debounced, identityResolverUrl],
    queryFn: ({ signal }) =>
      searchActorsTypeahead(debounced, { identityResolverUrl, signal }),
    // debounced is checked too: it's still the email for a moment after the
    // field stops holding one.
    enabled: debounced.length > 0 && !isEmail && !looksLikeEmail(debounced),
    staleTime: 60 * 1000,
    retry: false,
  });
  // Suggestions for an older query are hidden until the current one lands,
  // so the list never offers accounts that don't match what's typed. An
  // account whose handle is already typed in full is left out: there's
  // nothing left to pick.
  const pending =
    query.length > 0 && !isEmail && (query !== debounced || isFetching);
  const items =
    pending || isError || isEmail
      ? []
      : suggestions.filter((a) => actorValue(a) !== query);
  // The popup only opens when there's something to pick. While it's open,
  // the rest of the dialog is hidden from assistive tech and partly covered,
  // so loading, empty and error states show inline instead, and a typed
  // handle can be submitted straight away.
  const hint =
    !query || isEmail || pending
      ? null
      : isError
        ? "Couldn't load suggestions. You can still type a full handle."
        : items.length === 0 && !looksComplete(query)
          ? "No matching accounts. You can still type a full handle or DID."
          : null;

  return (
    <Combobox<Actor>
      items={items}
      filter={null}
      // The field's value is its text, not a picked actor. Combobox resets
      // its input to the selected item's label when it closes, which would
      // wipe a handle typed by hand, so only typing changes the text here
      // and a picked actor is written in through onValueChange.
      value={null}
      inputValue={value}
      onInputValueChange={(v, { reason }) => {
        if (reason === "input-change") onValueChange(v);
      }}
      onValueChange={(actor) => {
        if (actor) onValueChange(actorValue(actor));
      }}
      itemToStringLabel={actorValue}
    >
      <ComboboxInput
        autoComplete="off"
        showTrigger={false}
        className="w-full"
        {...inputProps}
      >
        {pending && (
          <Spinner
            aria-label="Searching"
            className="text-muted-foreground absolute top-1/2 right-3 -translate-y-1/2"
          />
        )}
      </ComboboxInput>
      {hint && (
        <p role="status" className="text-muted-foreground px-3 text-xs">
          {hint}
        </p>
      )}
      {items.length > 0 && (
        <ComboboxContent>
          <ComboboxList>
            {(actor: Actor) => (
              <ComboboxItem key={actor.did} value={actor}>
                <UserAvatar actor={actor} size="sm" />
                <span className="flex min-w-0 flex-col">
                  <span className="truncate font-medium">
                    {actorLabel(actor)}
                  </span>
                  {actor.handle && actor.displayName?.trim() && (
                    <span className="text-muted-foreground truncate text-xs">
                      @{actor.handle}
                    </span>
                  )}
                </span>
              </ComboboxItem>
            )}
          </ComboboxList>
        </ComboboxContent>
      )}
    </Combobox>
  );
}
