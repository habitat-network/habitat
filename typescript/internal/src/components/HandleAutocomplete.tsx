import { useDebounce } from "@uidotdev/usehooks";
import { useQuery } from "@tanstack/react-query";
import type { ComponentProps } from "react";
import {
  Autocomplete,
  AutocompleteContent,
  AutocompleteInput,
  AutocompleteItem,
  AutocompleteList,
} from "./ui/autocomplete";
import { Spinner } from "./ui/spinner";
import { UserAvatar } from "./UserAvatar";
import { type Actor, actorLabel } from "../types/Actor";
import { searchActorsTypeahead } from "../bskyPublicApi";

const DEBOUNCE_MS = 250;

type HandleAutocompleteProps = {
  // The text in the input: whatever was typed, or the handle of a picked
  // suggestion (its DID when it has no handle).
  value: string;
  onValueChange: (value: string) => void;
  // Origin of the Habitat server that resolves whole handles bsky doesn't
  // know (see searchActorsTypeahead).
  identityResolverUrl?: string;
} & Omit<
  ComponentProps<typeof AutocompleteInput>,
  "value" | "onChange" | "defaultValue"
>;

// actorValue is what picking an actor puts in the input.
const actorValue = (a: Actor) => a.handle ?? a.did;

// looksComplete is whether q reads as a whole handle or DID, which needs no
// suggestion to be invited.
const looksComplete = (q: string) =>
  q.startsWith("did:") || /^[^.\s]+(\.[^.\s]+)+$/.test(q);

// HandleAutocomplete is a handle input that suggests accounts from bsky's
// actor typeahead as you type. It stays a plain text field: a handle or DID
// typed in full works without picking a suggestion.
export function HandleAutocomplete({
  value,
  onValueChange,
  identityResolverUrl,
  ...inputProps
}: HandleAutocompleteProps) {
  const query = value.trim();
  const debounced = useDebounce(query, DEBOUNCE_MS);
  const {
    data: suggestions = [],
    isFetching,
    isError,
  } = useQuery<Actor[]>({
    queryKey: ["actorSearch", debounced, identityResolverUrl],
    queryFn: ({ signal }) =>
      searchActorsTypeahead(debounced, { identityResolverUrl, signal }),
    enabled: debounced.length > 0,
    staleTime: 60 * 1000,
    retry: false,
  });
  // Suggestions for an older query are hidden until the current one lands,
  // so the list never offers accounts that don't match what's typed. An
  // account whose handle is already typed in full is left out: there's
  // nothing left to pick.
  const pending = query.length > 0 && (query !== debounced || isFetching);
  const items =
    pending || isError
      ? []
      : suggestions.filter((a) => actorValue(a) !== query);
  // The popup only opens when there's something to pick. While it's open,
  // the rest of the dialog is hidden from assistive tech and partly covered,
  // so loading, empty and error states show inline instead, and a typed
  // handle can be submitted straight away.
  const hint = !query
    ? null
    : pending
      ? null
      : isError
        ? "Couldn't load suggestions. You can still type a full handle."
        : items.length === 0 && !looksComplete(query)
          ? "No matching accounts. You can still type a full handle or DID."
          : null;

  return (
    <Autocomplete
      items={items}
      filter={null}
      value={value}
      onValueChange={(v) => onValueChange(v)}
      itemToStringValue={actorValue}
    >
      <div className="relative">
        <AutocompleteInput autoComplete="off" {...inputProps} />
        {pending && (
          <Spinner
            aria-label="Searching"
            className="text-muted-foreground absolute top-1/2 right-3 -translate-y-1/2"
          />
        )}
      </div>
      {hint && (
        <p role="status" className="text-muted-foreground px-3 text-xs">
          {hint}
        </p>
      )}
      {items.length > 0 && (
        <AutocompleteContent>
          <AutocompleteList>
            {(actor: Actor) => (
              <AutocompleteItem key={actor.did} value={actor}>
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
              </AutocompleteItem>
            )}
          </AutocompleteList>
        </AutocompleteContent>
      )}
    </Autocomplete>
  );
}
