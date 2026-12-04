import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
  Spinner,
} from "internal/components/ui";
import { Search as SearchIcon } from "lucide-react";
import { useForm } from "react-hook-form";

// SearchBar is the query box for group search, used on Home and on the
// Search results page. Callers key it by the query in the URL, so
// navigating to another search resets what's typed.
export function SearchBar({
  q = "",
  busy = false,
  autoFocus = false,
  placeholder = "Search docs, files and connected tools",
  className,
  onSearch,
}: {
  q?: string;
  busy?: boolean;
  autoFocus?: boolean;
  placeholder?: string;
  className?: string;
  onSearch: (q: string) => void;
}) {
  const { register, handleSubmit } = useForm<{ q: string }>({
    defaultValues: { q },
  });
  return (
    <form
      role="search"
      className={className}
      onSubmit={handleSubmit((v) => onSearch(v.q.trim()))}
    >
      <InputGroup>
        <InputGroupAddon>
          <SearchIcon />
        </InputGroupAddon>
        <InputGroupInput
          autoFocus={autoFocus}
          aria-label="Search"
          placeholder={placeholder}
          {...register("q")}
        />
        <InputGroupAddon align="inline-end">
          {busy && <Spinner />}
          <InputGroupButton type="submit" variant="secondary">
            Search
          </InputGroupButton>
        </InputGroupAddon>
      </InputGroup>
    </form>
  );
}
