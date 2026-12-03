import { useDebounce } from "@uidotdev/usehooks";
import { useQuery } from "@tanstack/react-query";
import type { ComponentProps } from "react";
import {
  Autocomplete,
  AutocompleteContent,
  AutocompleteEmpty,
  AutocompleteInput,
  AutocompleteItem,
  AutocompleteList,
  AutocompleteStatus,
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

// HandleAutocomplete is a handle input that suggests accounts from bsky's
// actor typeahead as you type. It stays a plain text field: a handle or DID
// typed in full works without picking a suggestion.
export function HandleAutocomplete({
  value,
  onValueChange,
  identityResolverUrl,
  ...inputProps
}: HandleAutocompleteProps) {
  const query = value.trim().replace(/^@/, "");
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
  // so the list never offers accounts that don't match what's typed.
  const pending = query.length > 0 && (query !== debounced || isFetching);
  const items = pending || isError ? [] : suggestions;
  const status = !query ? null : pending ? "loading" : isError ? "error" : null;

  return (
    <Autocomplete
      items={items}
      filter={null}
      value={value}
      onValueChange={(v) => onValueChange(v)}
      itemToStringValue={actorValue}
    >
      <AutocompleteInput autoComplete="off" {...inputProps} />
      {query && (
        <AutocompleteContent>
          <AutocompleteStatus>
            {status === "loading" && (
              <>
                <Spinner aria-hidden />
                Searching…
              </>
            )}
            {status === "error" &&
              "Couldn't load suggestions. You can still type a full handle."}
          </AutocompleteStatus>
          {!status && (
            <AutocompleteEmpty>
              No matching accounts. You can still type a full handle or DID.
            </AutocompleteEmpty>
          )}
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
