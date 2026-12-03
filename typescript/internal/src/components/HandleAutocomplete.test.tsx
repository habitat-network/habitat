import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { HttpResponse, http } from "msw";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { server } from "../test/msw";
import { HandleAutocomplete } from "./HandleAutocomplete";

const TYPEAHEAD =
  "https://public.api.bsky.app/xrpc/app.bsky.actor.searchActorsTypeahead";
const RESOLVE = "https://pear.test/xrpc/com.atproto.identity.resolveIdentity";

let searches: string[] = [];
let resolves: string[] = [];

beforeEach(() => {
  searches = [];
  resolves = [];
  server.use(
    http.get(TYPEAHEAD, ({ request }) => {
      const q = new URL(request.url).searchParams.get("q") ?? "";
      searches.push(q);
      return HttpResponse.json({
        actors: [
          { did: "did:plc:alice", handle: "alice.test", displayName: "Alice" },
          { did: "did:plc:alex", handle: "alex.test" },
        ].filter((a) => a.handle.startsWith(q.slice(0, 2))),
      });
    }),
    http.get(RESOLVE, ({ request }) => {
      resolves.push(new URL(request.url).searchParams.get("identifier") ?? "");
      return HttpResponse.json({ error: "NotFound" }, { status: 400 });
    }),
  );
});

afterEach(cleanup);

function Harness({ onValue }: { onValue?: (v: string) => void }) {
  const [value, setValue] = useState("");
  return (
    <QueryClientProvider client={new QueryClient()}>
      <HandleAutocomplete
        aria-label="Invitee"
        identityResolverUrl="https://pear.test"
        value={value}
        onValueChange={(v) => {
          setValue(v);
          onValue?.(v);
        }}
      />
      <output data-testid="value">{value}</output>
    </QueryClientProvider>
  );
}

const input = () => screen.getByLabelText("Invitee") as HTMLInputElement;

// type focuses the input and sets its text, as typing would. The popup
// opens only for typed input, which carries an inputType (autofill doesn't).
function type(value: string) {
  input().focus();
  fireEvent.input(input(), { target: { value }, inputType: "insertText" });
}

describe("HandleAutocomplete", () => {
  it("suggests accounts from the bsky typeahead and fills the picked handle", async () => {
    render(<Harness />);
    type("al");

    const alice = await screen.findByText("Alice");
    expect(screen.getByText("@alice.test")).toBeTruthy();
    expect(screen.getByText("alex.test")).toBeTruthy();
    // A partial handle can't be resolved, so Habitat isn't asked.
    expect(searches).toEqual(["al"]);
    expect(resolves).toEqual([]);

    fireEvent.click(alice);
    await waitFor(() => expect(input().value).toBe("alice.test"));
    expect(screen.getByTestId("value").textContent).toBe("alice.test");
  });

  it("debounces requests while typing", async () => {
    render(<Harness />);
    for (const v of ["a", "al", "ali", "alic"]) {
      type(v);
    }
    await screen.findByText("Alice");
    expect(searches).toEqual(["alic"]);
  });

  it("keeps a typed handle that matches no suggestion", async () => {
    render(<Harness />);
    type("zed.example.com");
    await screen.findByText(/No matching accounts/);
    expect(input().value).toBe("zed.example.com");
    expect(resolves).toEqual(["zed.example.com"]);
  });

  it("shows an error when the typeahead fails, and keeps the input", async () => {
    server.use(
      http.get(TYPEAHEAD, () => HttpResponse.json({}, { status: 500 })),
    );
    render(<Harness />);
    type("al");
    await screen.findByText(/Couldn't load suggestions/);
    expect(input().value).toBe("al");
  });
});
