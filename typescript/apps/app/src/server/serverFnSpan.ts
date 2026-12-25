// Names a server function call's trace after the function, not its URL.
//
// Workers names an invocation's root span after the request, and every
// server function is answered at /_serverFn/<id>, where the id is a hash
// that Workers Observability redacts as ID-shaped. So every call showed up as
// `GET https://app.habitat.network/_serverFn/REDACTED`, and telling calls
// apart meant opening each trace. serverFnSpan (a global function
// middleware, see ../start.ts) renames the root span after the function, from
// the name Start's compiler gives it: `GET /_serverFn/listMcpServers`.
//
// Only a request to /_serverFn/ is renamed: during SSR a loader calls server
// functions directly, in the page's own request, whose root span keeps the
// page's URL. The first function in a request names it; one it calls in turn
// leaves it alone.

// The minimum of a Workers trace span that naming it takes.
export interface NameableSpan {
  updateName(name: string): unknown;
  setAttribute(key: string, value: string): unknown;
}

// SERVER_FN_PREFIX is TanStack Start's default serverFns.base.
const SERVER_FN_PREFIX = "/_serverFn/";

const named = new WeakSet<Request>();

// nameServerFnSpan names request's root span, root, after the server
// function name, when request is a call to it over HTTP and its root span
// isn't named yet.
export function nameServerFnSpan(
  request: Request,
  root: NameableSpan | undefined,
  name: string,
) {
  if (!root || named.has(request)) return;
  if (!new URL(request.url).pathname.startsWith(SERVER_FN_PREFIX)) return;
  named.add(request);
  root.updateName(`${request.method} ${SERVER_FN_PREFIX}${name}`);
  root.setAttribute("server_fn.name", name);
}
