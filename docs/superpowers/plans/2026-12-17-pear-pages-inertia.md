# pear-pages on Inertia and Laravel Sessions Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Serve pear's browser sign-in pages and the browser half of its OAuth flows from a standalone Laravel for Go `web.Kernel`, with Inertia page props and server-side sessions, replacing the gorilla/sessions cookie and the pages' JSON side-endpoints.

**Architecture:** `internal/webui` builds a standalone `*web.Kernel` (no `laravel.New`). Its middleware group is `StartSession` over a keyval-backed `session.Store`, then `ValidateCSRFToken`, then `inertia.Middleware`. The Kernel is mounted on pear's existing gorilla/mux router, but only on the paths it routes. `internal/oauthserver` registers its browser handlers on the Kernel's router as `func(*web.Request) *web.Response`. Flow state that parallel sign-ins share lives in keyval, keyed per request and bound to the Laravel session ID. pear-pages becomes an Inertia React app whose pages receive their data as props.

**Tech Stack:**

- Go 1.27: `go.laravel.com` v0.4.0, using only the packages `web`, `routing`, `middleware`, `session`, `inertia` and `config`; `ory/fosite`; `internal/keyval`.
- React 19 with `@inertiajs/react`, Vite, Tailwind, and the `internal` UI components.
- vitest; Playwright e2e in `e2e/`.

**Spec:** None written. The design is the user's direction in the planning conversation: "use Inertia and Laravel sessions for pear-pages with just the subpackages, not a full Laravel app". It is recorded below, together with the prototype's findings. Lines marked **Decision** are the planner's call.

## Design

### What the prototype established (`go.laravel.com` v0.4.0, `external/laravel-go`)

- **A bare `web.Kernel` works.** `routing.New()` → `StartSession{Store}` → `ValidateCSRFToken{}` → `inertia.Middleware{Version}` renders pages, answers Inertia XHR visits, returns 409 on an asset-version change, and rejects cross-site POSTs with 403. Validation errors redirect back and arrive as the `errors` prop. A garbage session cookie becomes a fresh session.
- **What pear must supply** (the full-app scope isn't there):
  - a `web.Views` implementation (two methods over `html/template`);
  - `inertia.Middleware.Version`, because otherwise it calls `vite.From`, which panics;
  - a `session.Store`, because the cookie driver needs `EncryptCookies` and so Laravel's encrypter;
  - the root view's script tags, because the `{{vite}}` template funcs need the app scope.
- **`vite.From` is out of reach, but `*vite.Vite` is not.** `vite.From` reads the request scope through `go.laravel.com/internal/scope`, which only `laravel.New` can attach. `vite.Vite{PublicDir, BuildDir, HotFile, Cache}` is exported, and its `Tags`, `ReactRefresh` and `ManifestHash` methods read only the CSP nonce from `ctx`. So pear builds its own `*vite.Vite` and passes its output to the root view and to `inertia.Middleware.Version`.
- **`*vite.Vite` reads from disk.** It uses `os.Stat`/`os.ReadFile` on `PublicDir/BuildDir/.vite/manifest.json` and on `HotFile`, with no `fs.FS`. Asset URLs are `"/" + BuildDir + "/" + file`. So the build must sit on disk at `<public>/ui/`, and pear stops embedding it.
- **Leave SSR off.** It needs `vite.From`.
- **A standard `http.Handler` mounted with `route.Handle` cannot reach the session.** Every handler that reads or writes flow state must be a Kernel route.
- **Error pages.**
  - `inertia.Middleware{ErrorPage: "Error"}` renders failures from `web.Abortf(status, msg)` as the `Error` page, with `error: {status, message}`.
  - 5xx messages are replaced with "Server Error" outside debug mode.
  - Requests that expect JSON are left alone.
- **Off-site redirects.** `inertia.Location(url)` returns 409 with `X-Inertia-Location` for Inertia visits and 302 for plain requests.
- **CSRF.** `ValidateCSRFToken` accepts `Sec-Fetch-Site: same-origin`, a `_token` form field, `X-CSRF-TOKEN`, or the `X-XSRF-TOKEN` header that Inertia's client sends.

### Decisions

1. **Kernel scope.** The Kernel serves the `/ui/login/*` pages and every browser OAuth endpoint that touches flow state:
   - `/oauth/authorize`, `/oauth-callback`, `/oauth/consent`, `/oauth/opensocial`, `/oauth/create-group`
   - `/mcp/oauth/authorize`, `/mcp/oauth/authorize/submit`

   Machine-facing endpoints stay on gorilla/mux unchanged: `/oauth/par`, `/oauth/token`, `/oauth/forget-login`, metadata, MCP register/token, XRPC.

2. **Sessions are server-side.** `webui.KeyvalSessions` stores payloads in keyval namespace `ui_sessions`, and the cookie carries only the 40-character session ID.

   | Cookie setting | Value          |
   | -------------- | -------------- |
   | Name           | `pear_session` |
   | Lifetime       | 30 minutes     |
   | `Secure`       | true           |
   | `HttpOnly`     | true           |
   | `SameSite`     | Lax            |

   Lax is enough because the PDS and Google callbacks are top-level GET navigations.

3. **Flow state is per request, not per browser.** A Laravel session is one record per browser, saved whole at the end of each request, so parallel flows would still overwrite each other. Each piece of state gets its own keyval key in namespace `oauth_flows`, has a 10-minute TTL, and records the session ID it belongs to:

   | Key                  | Holds        | Removed                       |
   | -------------------- | ------------ | ----------------------------- |
   | `bind:<requestKey>`  | session ID   | stays until its 10-minute TTL |
   | `hop:<state>`        | `loginHop`   | taken with `Consume`          |
   | `proof:<requestKey>` | `loginProof` | stays until its 10-minute TTL |
   | `hint:<requestKey>`  | `signInHint` | stays until its 10-minute TTL |

   The request key travels in page URLs as `?request=<key>`. A step whose record belongs to another session fails, as do steps whose record is missing.
   - **Binding.** `/oauth/authorize` and `/mcp/oauth/authorize` bind the request to the current session and overwrite any earlier binding, so the latest browser to start owns the flow.
   - **What stays in the Laravel session:** only its CSRF token, flash data and validation errors.

4. **Pages get their data as props.**
   - The GET JSON endpoints are deleted: `GET /oauth/consent`, `GET /oauth/opensocial`, `GET /oauth/create-group`, and the MCP page's search params.
   - `createGroupForm` is deleted too. Inertia's `useForm` keeps what the person typed, and the server returns field errors with `web.Invalid`.
5. **Form submission style.**
   - **Consent is a native `<form method="POST">` with a hidden `_token`.** fosite may answer with a redirect or a `form_post` HTML page, and an Inertia XHR can't follow either.
   - **Opensocial, create-group and MCP use Inertia `useForm().post`.** They validate, then leave with `inertia.Location`.
   - **Disambiguate stays a native GET form** to `/oauth/authorize`.
6. **pear builds fosite's authorize responses as `*web.Response`.** It doesn't use fosite's `WriteAuthorizeResponse`/`WriteAuthorizeError` (which take an `http.ResponseWriter`) or an `httptest` recorder.
   - `authorizeRedirect` and `authorizeError` copy those two writers for the response modes pear's clients allow. `client.GetResponseModes()` lists only default, query and fragment, so fosite rejects `form_post` before a response is written, and pear configures no response-mode extension.
   - They return the redirect URL as well as the response. A handler reached by an Inertia visit can then leave with `inertia.Location(url)` instead of a 303 that the XHR would follow across origins.
   - A parity test runs fosite's writers into a recorder and compares the results with pear's. That test is the only place a recorder is used. It catches drift when fosite is upgraded.
7. **Browser routes fail with `web.Abortf`.** That renders the `Error` page for browsers and Laravel's JSON for requests that expect JSON. This replaces `httpx.Write*` and the raw `err.Error()` leaks in those handlers.
8. **The login-hint cookie stays.** It keeps its own signing and domain, but `set` and `clear` return `*http.Cookie` for `res.WithCookie` instead of writing to `w`.
9. **Dead pages are deleted, not ported.** `admin/login`, `admin/index` and `login/habitat` call endpoints no Go code serves (`/admin/*`, `network.habitat.admin.*`, `network.habitat.org.loginMember`), and nothing links to them.
10. **Assets.**
    - **One `*vite.Vite`:** `&vite.Vite{PublicDir: <--ui_public_dir>, BuildDir: "ui", HotFile: <hot>, Cache: true}`. The root view writes `v.ReactRefresh(ctx)` then `v.Tags(ctx, "src/main.tsx")`.
    - **Production:** Vite builds into `internal/webui/public/ui` with `build.manifest: true`. The image copies it to `/app/public/ui`, and `--ui_public_dir` defaults to `/app/public`. The Inertia version is `v.ManifestHash()`, read once in `New`; a missing manifest makes `New` fail. Other `/ui/` paths are served by `http.FileServer(http.Dir(<public>))`. The `//go:embed all:dist` and the committed `internal/webui/dist/.gitkeep` go away.
    - **Development** (`--ui_dev_proxy` set): `New` writes a hot file containing `/ui` into a temp dir and points `HotFile` at it. `Tags` then emits `/ui/@vite/client` and `/ui/src/main.tsx`, and `ReactRefresh` imports `/ui/@react-refresh`. Those are same-origin paths, which the reverse proxy forwards to the dev server as it does today, so the browser never needs the dev server's own host. The version is `"dev"`; no manifest is read.

## Global Constraints

- Pin `go.laravel.com v0.4.0` in `go.mod` (root module) and let `cmd/pear/go.mod` pick it up. Use only the packages `web`, `routing`, `middleware`, `session`, `inertia`, `config` and `vite` (the `*vite.Vite` type and its methods only). Never call `laravel.New`, `laravel.Run`, `vite.From`, `view.*` or `crypt.*`; they need the full-app scope and panic without it.
- Keep public URLs exactly as they are: `/oauth/authorize`, `/oauth-callback` (registered with PDSes and Google), `/oauth/consent`, `/oauth/opensocial`, `/oauth/create-group`, `/mcp/oauth/authorize`, `/mcp/oauth/authorize/submit`, `/ui/login/{consent,opensocial,create-group,mcp,disambiguate}`.
- Keep these user-visible strings, which the e2e harness (`e2e/harness/pages/memberLogin.ts`) and people rely on:
  - the MCP page's `alice.example.com` placeholder, "Continue" button and "Couldn't sign in with that handle. Check it and try again." error;
  - "Enter your handle.";
  - every create-group field error message in `group_create.go` (`errHandleTaken`, `errHandleInvalid`, "The group needs a name.", "We couldn't find that account. Check your handle and try again.").
- Flow and session TTLs are 10 minutes (`oauth_flows`) and 30 minutes (`ui_sessions`).
- Follow the repo's conventions: no `context.WithValue` in pear code, comments explain why, existing comments are kept.
- Go tests: `go test ./internal/webui/... ./internal/oauthserver/...` from the repo root. Frontend: `pnpm --filter pear-pages exec vitest run` and `pnpm --filter pear-pages exec tsc --noEmit`.
- Go tests that POST to Kernel routes send `Sec-Fetch-Site: same-origin`; Go's HTTP client doesn't send it on its own.

## Review Focus

1. **Two sign-ins in one browser at once** (two tabs, or opensocial's nested PDS login). Each should finish with its own request, and neither should see "unknown or expired login state". Covered in Task 2, `TestFlowStoreParallelFlowsDoNotCollide`, and Task 3, `TestParallelAuthorizeFlowsBothComplete`.
2. **A stale or foreign cookie** (an old `auth-session` cookie, a `pear_session` ID the store doesn't hold, or a garbage value). The page should load with a fresh session, not a 400 or 500. Covered in Task 1, `TestKernelGarbageSessionCookieStartsFresh`.
3. **A request key pasted into another browser** (`/ui/login/consent?request=<key>` opened elsewhere). The page should refuse with the Error page (400). It must not show or approve the other browser's request. Covered in Task 3, `TestConsentRefusesRequestBoundToAnotherSession`.
4. **A consent POST from a cross-site page.** It should be rejected with 403 before fosite runs. Covered in Task 1, `TestKernelRejectsCrossSitePost`.
5. **Inertia assets change between deploys while a page is open.** The next Inertia visit should do a full reload (409 `X-Inertia-Location`), not render with stale JS. Covered in Task 1, `TestKernelVersionMismatchForcesReload`.

---

## File Structure

```
internal/webui/
  webui.go          # New(Options) (*UI, error); UI.ServeHTTP, UI.Paths. Builds the Kernel, mounts assets.
  sessions.go       # KeyvalSessions(kv, lifetime) session.Store
  views.go          # rootView (web.Views over html/template); asset tags from *vite.Vite
  app.html          # root view template (embedded)
  webui_test.go     # replaces the static-handler tests
internal/oauthserver/
  flows.go          # flowStore over keyval: bind/owns, hops, proofs, hints
  flows_test.go
  browser.go        # (*OAuthServer).BrowserRoutes(*routing.Router); page handlers
  authorize_response.go       # authorizeRedirect, authorizeError: fosite's authorize writers as *web.Response
  authorize_response_test.go  # parity with fosite's writers
  browser_test.go   # Kernel-level tests (helper newBrowser)
  oauth_server.go   # authorize/callback/consent become web.Handlers; gorilla/sessions removed
  group_create.go, mcp.go   # create-group/MCP handlers become web.Handlers (opensocial is in oauth_server.go)
  login_hint_cookie.go                      # set/clear return *http.Cookie
cmd/pear/
  main.go           # mounts webui.UI; drops the 7 browser HandleFunc registrations
  components.go     # builds UI sessions store; passes to pearapp
internal/pearapp/pearapp.go   # field UISessions session.Store
typescript/apps/pear-pages/
  src/main.tsx                          # createInertiaApp
  src/pages/Error.tsx
  src/pages/login/{consent,opensocial,create-group,mcp,disambiguate}.tsx
  src/components/{Brand.tsx,ScopeAccordion.tsx,scopes.ts}   # kept
  vite.config.ts, package.json, index.html (deleted)
  src/routes/**, src/router.tsx, src/routeTree.gen.ts      # deleted
```

---

### Task 1: Standalone Kernel and keyval session store in `internal/webui`

**Files:**

- Modify: `go.mod`, `go.sum` (add `go.laravel.com v0.4.0`)
- Rewrite: `internal/webui/webui.go`
- Create: `internal/webui/sessions.go`, `internal/webui/views.go`, `internal/webui/app.html`
- Rewrite: `internal/webui/webui_test.go`

**Interfaces:**

- Consumes: `keyval.Store` (`Put`, `Get`, `Delete`, `ErrNotFound`).
- Produces:
  - `type Options struct { DevServer string; PublicDir string; Sessions session.Store; Routes func(rt *routing.Router) }`. `PublicDir` holds the build at `PublicDir/ui`; it is ignored when `DevServer` is set. Tests pass a `t.TempDir()` holding `ui/.vite/manifest.json`.
  - `func New(opts Options) (*UI, error)`
  - `func (u *UI) ServeHTTP(w http.ResponseWriter, r *http.Request)`. Routed paths go to the Kernel. Other `/ui/` paths go to `http.FileServer(http.Dir(PublicDir))` (production) or to the dev-server reverse proxy.
  - `func (u *UI) Paths() []string`: the URI of every route `opts.Routes` registered, for pear to mount.
  - `func KeyvalSessions(kv keyval.Store, lifetime time.Duration) session.Store`
  - Kernel config: `cfg.App.Name = "Habitat"`, `cfg.Session.Cookie = "pear_session"`, `Lifetime = 30*time.Minute`, `Secure` on, `HTTPOnly` on, `SameSite = http.SameSiteLaxMode`.
  - Route group middleware, in order: `middleware.StartSession{Store: opts.Sessions}`, `middleware.ValidateCSRFToken{}`, `inertia.Middleware{Version: <v.ManifestHash() | "dev">, ErrorPage: "Error"}`.

- [ ] **Step 1: Add the dependency.** Run `go get go.laravel.com@v0.4.0` in the repo root. Expected: `go.mod` lists `go.laravel.com v0.4.0`.
- [ ] **Step 2: Write failing tests in `webui_test.go`.** Each test builds a UI with `KeyvalSessions(keyval_testutil.New(t), 30*time.Minute)` and test routes:
  - a `GET /ui/login/test` that calls `inertia.Render("login/test", inertia.Props{"x": 1})` and puts `"seen"` in the session;
  - a `POST /ui/login/test` that echoes the session value;
  - a `GET /ui/login/fail` that returns `web.Abortf(400, "This sign-in request expired.")`.

  The tests:
  - `TestKernelRendersRootViewWithPageJSON`: GET → 200 `text/html`; the body contains `<script data-page="app" type="application/json">` and `"component":"login/test"`.
  - `TestKernelInertiaVisitReturnsJSON`: with `X-Inertia: true` and a matching `X-Inertia-Version` → 200 `application/json` with `props.x == 1`.
  - `TestKernelVersionMismatchForcesReload`: `X-Inertia-Version: stale` → 409 with `X-Inertia-Location` set.
  - `TestKernelSessionCookieIsServerSide`: the `pear_session` cookie is 40 characters, `HttpOnly`, `SameSite=Lax`, `MaxAge=1800`. A follow-up POST with `Sec-Fetch-Site: same-origin` and that cookie echoes `"seen"`.
  - `TestKernelRejectsCrossSitePost`: POST with `Sec-Fetch-Site: cross-site` → 403.
  - `TestKernelGarbageSessionCookieStartsFresh`: `pear_session=not-a-real-id`, and separately `auth-session=<anything>` → 200.
  - `TestKernelAbortRendersErrorPage`: GET `/ui/login/fail` → 400 HTML whose page JSON has `"component":"Error"` and `"message":"This sign-in request expired."`.
  - `TestUIPathsListsRoutes`: `Paths()` contains `/ui/login/test` and `/ui/login/fail`.
  - `TestUIServesBuiltAssets`: `ui/assets/x.js` in the temp `PublicDir` is served at `/ui/assets/x.js` with 200.
  - `TestRootViewWritesManifestTags`: the HTML contains `<script type="module" src="/ui/assets/main.js">`.
  - `TestNewFailsWithoutManifest`: an empty `PublicDir` and no `DevServer` → `New` returns an error wrapping `vite.ErrNoManifest`.
  - `TestRootViewDevModeLoadsViteClient`: with `DevServer` set and an empty `PublicDir`, the HTML contains `/ui/@react-refresh`, `/ui/@vite/client` and `/ui/src/main.tsx`, and the Inertia version is `"dev"`.

- [ ] **Step 3: Run them to verify they fail.** Run `go test ./internal/webui/...`. Expected: compile errors (`New`, `Options`, `KeyvalSessions` undefined).
- [ ] **Step 4: Implement `KeyvalSessions`** in `sessions.go`.
  - `Read` returns `nil, nil` on `keyval.ErrNotFound`.
  - `Write` calls `Put(id, payload, lifetime)`.
  - `Destroy` ignores `ErrNotFound`.
- [ ] **Step 5: Implement `views.go` and `app.html`.**
  - `rootView` implements `web.Views` (`Has` and `Render`) over a template parsed from embedded `app.html`. The template takes `.Head`, `.Body` and `.Data.assets`.
  - `newVite(publicDir, devServer string) (*vite.Vite, string, error)` returns the `*vite.Vite` and the Inertia version:
    - **production:** `&vite.Vite{PublicDir: publicDir, BuildDir: "ui", HotFile: "", Cache: true}`; the version is `v.ManifestHash()`, and its error is returned;
    - **dev:** the same with `HotFile` set to a temp file containing `/ui` (made with `os.MkdirTemp`); the version is `"dev"`.
  - A group middleware computes `refresh := v.ReactRefresh(ctx)` and `tags, err := v.Tags(ctx, "src/main.tsx")` and passes them with `inertia.ViewData(r, "assets", refresh+"\n"+tags)`. A `Tags` error becomes `web.Abortf(500, ...)`.
  - Don't parse the manifest or hash it in pear; `*vite.Vite` does both.
- [ ] **Step 6: Implement `New`, `ServeHTTP` and `Paths`** in `webui.go`.
  - Build `routing.New()`, apply the group middleware above to everything `opts.Routes` registers, then call `rt.Handler()`.
  - Construct `&web.Kernel{Config: cfg, Handler: h, Views: rootView{...}}`.
  - Take `Paths` from `rt.Routes()`.
  - Keep the existing `httputil.NewSingleHostReverseProxy` for dev.
  - Delete `//go:embed all:dist`, `internal/webui/dist/.gitkeep` and the `!internal/webui/dist/` lines in `.gitignore`; ignore `internal/webui/public/` instead.
- [ ] **Step 7: Run the tests to verify they pass.** Run `go test ./internal/webui/...`. Expected: PASS.
- [ ] **Step 8: Commit.**
  ```bash
  git add go.mod go.sum internal/webui
  git commit -m "webui: serve pages from a standalone Laravel Kernel with keyval sessions"
  ```

### Task 2: Per-request flow state in keyval

**Files:**

- Create: `internal/oauthserver/flows.go`, `internal/oauthserver/flows_test.go`

**Interfaces:**

- Consumes: `keyval.Store` (`Put`, `Get`, `Consume`); the existing `loginHop`, `loginProof` and `signInHint` types (unchanged JSON shapes).
- Produces: `type flowStore struct{ kv keyval.Store }` with TTL `flowTTL = 10 * time.Minute`, and these methods. `browser` is `r.Session().ID()`.

  | Method                                                          | Behaviour                                                                                        |
  | --------------------------------------------------------------- | ------------------------------------------------------------------------------------------------ |
  | `bind(ctx, requestKey, browser string) error`                   | Binds the request to this session, overwriting any earlier binding.                              |
  | `owns(ctx, requestKey, browser string) bool`                    | True only if the request is bound to this session.                                               |
  | `saveHop(ctx, state, browser string, hop loginHop) error`       | Errors when `state == ""`.                                                                       |
  | `takeHop(ctx, state, browser string) (loginHop, bool)`          | `Consume`s the hop. False when it's missing, belongs to another session, or `hop.Subject == ""`. |
  | `saveProof(ctx, browser string, p loginProof) error`            | Keyed by `p.RequestKey`.                                                                         |
  | `proof(ctx, requestKey, browser string) (loginProof, bool)`     |                                                                                                  |
  | `saveHint(ctx, requestKey, browser string, h signInHint) error` | A zero hint deletes the record.                                                                  |
  | `hint(ctx, requestKey, browser string) signInHint`              | Zero when missing or foreign.                                                                    |

- [ ] **Step 1: Write failing tests** in `flows_test.go`, using `keyval_testutil.New(t)`:
  - `TestFlowStoreBindAndOwns`: after `bind(k, "A")`, `owns(k, "A")` is true and `owns(k, "B")` is false. After `bind(k, "B")`, `owns(k, "A")` is false.
  - `TestFlowStoreTakeHopOnce`: save, then take → true. A second take → false.
  - `TestFlowStoreTakeHopRefusesOtherSession`: saved by "A", taken by "B" → false, and taking it afterwards as "A" still works.
  - `TestFlowStoreParallelFlowsDoNotCollide`: same session, two request keys, two states. Each `proof` and `takeHop` returns its own values.
  - `TestFlowStoreSaveHopNeedsState`: `saveHop(ctx, "", ...)` returns an error.
  - `TestFlowStoreZeroHintDeletes`: after saving a hint and then the zero hint, `hint` returns zero.
- [ ] **Step 2: Run them to verify they fail.** Run `go test ./internal/oauthserver/ -run TestFlowStore`. Expected: compile error (`flowStore` undefined).
- [ ] **Step 3: Implement `flowStore`** in `flows.go`.
  - Store records as `struct{ Browser string; Value T }` under the key prefixes from Decision 3.
  - "Owns" compares `Browser`.
  - `takeHop` uses `Consume`, then checks `Browser`. On a mismatch it puts the record back with the remaining TTL, using `flowTTL`, so a foreign tab can't burn another tab's hop.
- [ ] **Step 4: Run them to verify they pass.** Run `go test ./internal/oauthserver/ -run TestFlowStore`. Expected: PASS.
- [ ] **Step 5: Commit.**
  ```bash
  git add internal/oauthserver/flows.go internal/oauthserver/flows_test.go
  git commit -m "oauthserver: keep sign-in flow state per request in keyval"
  ```

### Task 3: Browser OAuth handlers as Kernel routes

This task moves every handler that used `sessionStore` in one step, because the flows pass through each other (authorize → opensocial or create-group → callback → consent; MCP → callback → consent), and a half-moved flow can't complete.

**Files:**

- Create: `internal/oauthserver/browser.go`, `internal/oauthserver/browser_test.go`
- Modify: `internal/oauthserver/oauth_server.go` (authorize, callback, consent, continueToConsent, finishAuthorize, retrieveAuthorizeRequest, opensocial; delete `sessionStore`, `sessionName`, the cookie-key constants, `saveLoginHop`/`takeLoginHop`/`loadLoginHops`)
- Modify: `internal/oauthserver/group_create.go` (delete `createGroupForm`, `loadCreateGroupForm`, `sendBackToCreateGroup`, the session versions of `loadSignInHint`/`saveSignInHint`), `internal/oauthserver/mcp.go`
- Modify: `internal/oauthserver/login_hint_cookie.go`
- Modify tests: `oauth_server_test.go`, `group_create_test.go`, `group_login_test.go`, `mcp_test.go`, `login_hint_cookie_test.go`, `login_hint_test.go`

**Interfaces:**

- Consumes:
  - `webui.New`, `webui.Options`, `webui.KeyvalSessions` (Task 1), used by tests only;
  - `flowStore` (Task 2), built in `NewOAuthServer` from `kv.Namespace("oauth_flows")`. `NewOAuthServer`'s parameters are unchanged.
- Produces:
  - `func (o *OAuthServer) BrowserRoutes(rt *routing.Router)`, which registers:

    | Method    | Path                          | Handler                                           |
    | --------- | ----------------------------- | ------------------------------------------------- |
    | GET, POST | `/oauth/authorize`            | `authorize`                                       |
    | GET       | `/oauth-callback`             | `callback`                                        |
    | POST      | `/oauth/consent`              | `consent`                                         |
    | POST      | `/oauth/opensocial`           | `opensocial`                                      |
    | POST      | `/oauth/create-group`         | `createGroup` (only when `o.groupCreator != nil`) |
    | GET       | `/mcp/oauth/authorize`        | `mcpAuthorize`                                    |
    | POST      | `/mcp/oauth/authorize/submit` | `mcpAuthorizeSubmit`                              |
    | GET       | `/ui/login/consent`           | `consentPage`                                     |
    | GET       | `/ui/login/opensocial`        | `opensocialPage`                                  |
    | GET       | `/ui/login/create-group`      | `createGroupPage`                                 |
    | GET       | `/ui/login/mcp`               | `mcpPage`                                         |
    | GET       | `/ui/login/disambiguate`      | `disambiguatePage`                                |

    All handlers have the type `web.Handler`.

  - `func pagePath(path, requestKey string) string` returns e.g. `/ui/login/consent?request=<key>`. It replaces the bare `consentPath`, `opensocialPath`, `createGroupPath` and `disambiguationPath` redirects. Keep those constants as the path part.
  - In `authorize_response.go`:
    - `func authorizeRedirect(ar fosite.AuthorizeRequester, resp fosite.AuthorizeResponder) (string, *web.Response)` mirrors `(*fosite.Fosite).WriteAuthorizeResponse` (v0.49.0, `authorize_write.go`):
      - copy `*ar.GetRedirectURI()` (fosite mutates its own copy in place);
      - **fragment mode:** clear `Fragment`, then append `"#" + params.Encode()` when there are parameters;
      - **query and default modes:** `q.Set` each parameter over the URI's own query, then `RawQuery = q.Encode()`;
      - return `web.Redirect(loc).WithStatus(303)`, with every `resp.GetHeader()` entry, `Cache-Control: no-store` and `Pragma: no-cache`.
      - Build the URL directly. Don't use `web.Response.WithQuery`: it appends, which would duplicate a key already in the client's redirect URI.
    - `func (o *OAuthServer) authorizeError(ctx context.Context, ar fosite.AuthorizeRequester, err error) (string, *web.Response)` mirrors `(*fosite.Fosite).WriteAuthorizeError` (`authorize_error.go`):
      - `rfc := fosite.ErrorToRFC6749Error(err).WithLegacyFormat(cfg.GetUseLegacyErrorFormat(ctx)).WithExposeDebug(cfg.GetSendDebugMessagesToClients(ctx))`. `cfg` is the `*fosite.Config` that `New` builds; keep it on `OAuthServer`.
      - **`ar == nil` or `!ar.IsRedirectURIValid()`:** return `""` and `web.JSON(rfc).WithStatus(rfc.CodeField)` with the no-store headers.
      - **otherwise:** `v := rfc.ToValues(); v.Set("state", ar.GetState())`. Fragment mode appends `"#" + v.Encode()`. Query and default modes `v.Add` the URI's own query values (fosite keeps both on this path), then set `RawQuery`. Return a 303 as above.
    - `func leave(r *web.Request, loc string, res *web.Response) *web.Response` returns `inertia.Location(loc)` when `r` carries `X-Inertia` and `loc != ""`, else `res`.
  - Off-site redirects use `inertia.Location(url)`.
  - `loginHintCookie.set(ctx, dir, did) *http.Cookie` and `loginHintCookie.clear() *http.Cookie`. `HandleForgetLogin` stays a net/http handler and calls `http.SetCookie(w, o.loginHint.clear())`.
  - Page props. Each page handler first checks `o.flows.owns(ctx, request, r.Session().ID())` and that the PAR session exists, else returns `web.Abortf(400, "This sign-in request expired. Go back to the app you came from and try again.")`.

    | Page component       | Props                                                                                                                                                                   |
    | -------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
    | `login/consent`      | `request`, plus today's GET `/oauth/consent` JSON fields (`scopes`, `described`, `spaceTypes`, `clientId`, `clientName`, `clientUri`, `logoUri`, `tosUri`, `policyUri`) |
    | `login/opensocial`   | `request`, `orgProfile`, `clientName`, `clientUri`, `logoUri`, `member`, `memberFixed`                                                                                  |
    | `login/create-group` | `request`, `clientName`, `clientUri`, `logoUri`, `creator`, `creatorFixed`                                                                                              |
    | `login/mcp`          | `request`, `clientName`, `loginHint` (the request's `login_hint`, else the remembered login, unless `asksForAccount`)                                                   |
    | `login/disambiguate` | `request`                                                                                                                                                               |

  - Form fields:

    | Endpoint     | Fields                                                                           |
    | ------------ | -------------------------------------------------------------------------------- |
    | consent      | `request`                                                                        |
    | opensocial   | `request`, `handle`                                                              |
    | create-group | `request`, `handle`, `displayName`, `description`, `creator`                     |
    | MCP submit   | `request`, `handle`                                                              |
    | disambiguate | a GET to `/oauth/authorize` with `request_uri=<request>&disambiguation=<handle>` |

    Each POST handler checks `owns` first. Field errors are `web.Invalid(field, message)`, with the messages from Global Constraints.

- [ ] **Step 1: Add the test helper** in `browser_test.go`: `newBrowser(t, o *OAuthServer) http.Handler`. It returns `webui.New(webui.Options{Sessions: webui.KeyvalSessions(keyval_testutil.New(t), 30*time.Minute), Routes: o.BrowserRoutes, PublicDir: dir})`, where `dir := t.TempDir()` holds `ui/.vite/manifest.json` with `{"src/main.tsx":{"file":"assets/main.js"}}`. Wrap it so every request to a Kernel route has `Sec-Fetch-Site: same-origin` unless the test set one.
- [ ] **Step 2: Rewrite the end-to-end tests to drive the Kernel.** Every `httptest.NewTLSServer(...switch r.URL.Path...)` in `oauth_server_test.go`, `group_create_test.go`, `group_login_test.go` and `mcp_test.go` becomes a mux. In that mux, the browser paths go to `newBrowser(t, oauthServer)`, and `/oauth/par`, `/oauth/token`, metadata and `/resource` stay on their net/http handlers. Replace each page stand-in like this:

  | Today                                                                       | After                                                                                                                          |
  | --------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------ |
  | `/ui/login/disambiguate` redirects to `/oauth/authorize?disambiguation=...` | The test GETs the page (`request` prop), then GETs `/oauth/authorize?request_uri=<request>&disambiguation=example.handle.com`. |
  | `GET /oauth/consent` JSON                                                   | The test GETs `/ui/login/consent?request=<key>` with `X-Inertia: true` and asserts `props.scopes`.                             |
  | Teapot `/ui/login/consent`                                                  | Removed.                                                                                                                       |
  | Opensocial and create-group JSON GETs                                       | The page GETs with `X-Inertia: true`.                                                                                          |
  | Their form POSTs                                                            | Form posts with `request`, plus `X-Inertia: true`. They assert 409 and an `X-Inertia-Location` that points at the PDS.         |
  | MCP submit JSON body, `{redirect}` response                                 | Form post `request`, `handle` with `X-Inertia: true`; asserts 409 `X-Inertia-Location`.                                        |
  | MCP error cases                                                             | Assert a 302 back, then the next page visit's `props.errors.handle` equals the exact message.                                  |
  | `oauth_server_test.go:1651` (reads `sessionStore` directly)                 | Asserts through `o.flows` instead.                                                                                             |

  Keep every existing assertion about codes, scopes, subjects, tokens and status codes. Add these tests:
  - `TestParallelAuthorizeFlowsBothComplete`: one cookie jar. Start PAR flow A, start PAR flow B, finish B's callback and consent, then finish A's. Both clients get codes for their own request.
  - `TestConsentRefusesRequestBoundToAnotherSession`: flow started in jar A. Jar B GETs `/ui/login/consent?request=<A's key>` → 400 Error page, and POSTs `/oauth/consent` → 400. Neither returns a code.
  - `TestCallbackUnknownStateRendersErrorPage`: `GET /oauth-callback?state=nope` → 400. With `Accept: text/html` the body is the `Error` page; with `Accept: application/json` it's JSON.
  - `TestStaleAuthSessionCookieDoesNotBreakAuthorize`: a request carrying an old `auth-session=garbage` cookie completes the flow.
  - `TestLoginHintCookieSetOnCallback`: the callback response sets `habitat_login_hint` with the same attributes as today.

- [ ] **Step 2b: Write the parity test** in `authorize_response_test.go`: `TestAuthorizeResponsesMatchFosite`. It is table-driven over:
  - response mode: default, query, fragment;
  - a redirect URI with and without its own query (including a key that the response also sets, such as `state`);
  - success (`NewAuthorizeResponse` parameters plus `iss`, and a custom response header);
  - errors: `ErrInvalidRequest.WithHint(...)` and `ErrAccessDenied`, each with a valid and with an invalid redirect URI.

  For each case, run `o.provider.WriteAuthorizeResponse` or `WriteAuthorizeError` into `httptest.NewRecorder()`. Serve pear's `*web.Response` through a one-route `web.Kernel`. Compare the status, the parsed `Location` (scheme, host, path, query values and fragment values compared as sets, since key order differs), `Cache-Control`, `Pragma`, any custom headers, and the JSON body for invalid URIs. Ignore the `Content-Type` charset suffix.
  - Add `TestLeaveUsesInertiaLocation`: with `X-Inertia: true`, `leave` gives 409 and an `X-Inertia-Location` equal to the URL; without it, the 303 is returned unchanged.

- [ ] **Step 3: Run them to verify they fail.** Run `go test ./internal/oauthserver/...`. Expected: compile errors (`BrowserRoutes`, `newBrowser`, `authorizeRedirect`, `authorizeError` undefined).
- [ ] **Step 4: Implement `authorize_response.go`** (`authorizeRedirect`, `authorizeError`, `leave`) and run `go test ./internal/oauthserver/ -run 'AuthorizeResponsesMatchFosite|LeaveUsesInertiaLocation'`. Expected: PASS. Then implement `browser.go`: `BrowserRoutes`, the five page handlers and `pagePath`.
- [ ] **Step 5: Convert `authorize`, `callback`, `consent` and `continueToConsent`** in `oauth_server.go to `web.Handler`.
  - `retrieveAuthorizeRequest` takes `(r *web.Request)` and returns `(fosite.AuthorizeRequester, string, *web.Response)`; a non-nil response means stop. It binds with `o.flows.bind` whenever it resolves a request key.
  - Replace `session.Values`/`Save` with `o.flows` calls, keyed by `r.Session().ID()`.
  - `continueToConsent` saves the proof and returns `web.Redirect(pagePath(consentPath, key))`, or `finishAuthorize` when there are no scopes.
  - `finishAuthorize` takes `r *web.Request` and does `loc, res := authorizeRedirect(requester, resp); return leave(r, loc, res)`. It keeps `resp.AddParameter("iss", issuer)`.
  - Every `o.provider.WriteAuthorizeError(ctx, w, ar, err)` becomes `loc, res := o.authorizeError(ctx, ar, err); return leave(r, loc, res)` (Go can't pass a two-value call alongside `r`).
  - Server errors become `web.Abortf(500, ...)` after `o.metrics.*Err(...)`. Client errors keep their wording through `web.Abortf(400|401, msg)`.
- [ ] **Step 6: Convert `opensocial`** (`oauth_server.go`) **and `createGroup`** (`group_create.go`).
  - Validation failures return `web.Invalid(field, message)` with today's messages.
  - On success: save the hop with `o.flows.saveHop`, then return `inertia.Location(redirectURL)`.
  - The sign-in hint is read with `o.flows.hint(ctx, request, browser)`. It is written by `authorize` with `o.flows.saveHint`.
- [ ] **Step 7: Convert `mcpAuthorize` and `mcpAuthorizeSubmit`** (`mcp.go`).
  - `mcpAuthorize` creates the PAR session, binds it, and redirects to `pagePath(MCPAuthorizePagePath, key)`. It no longer passes the client name or login hint as query parameters.
  - fosite errors go through `o.authorizeError` and `leave`, as in Step 5.
  - `mcpAuthorizeSubmit` reads form fields and leaves with `inertia.Location`.
- [ ] **Step 8: Change `loginHintCookie.set` and `clear`** to return `*http.Cookie`, and attach the cookies with `res.WithCookie`. Update `login_hint_cookie_test.go` to assert on the returned cookie.
- [ ] **Step 9: Remove gorilla/sessions** from `internal/oauthserver`: the store, its options, its imports, and `github.com/gorilla/sessions` in `go.mod` (`go mod tidy`). The exported `Handle{Authorize,Callback,Consent,Opensocial,CreateGroup,MCPAuthorize,MCPAuthorizeSubmit}` methods are deleted; `BrowserRoutes` replaces them.
- [ ] **Step 10: Run the tests to verify they pass.** Run `go test ./internal/oauthserver/...`. Expected: PASS, including the five new tests.
- [ ] **Step 11: Commit.**
  ```bash
  git add go.mod go.sum internal/oauthserver
  git commit -m "oauthserver: serve browser flows as Laravel Kernel routes with per-request flow state"
  ```

### Task 4: Mount the UI in pear

**Files:**

- Modify: `cmd/pear/main.go` (lines ~239-257, ~276-280), `cmd/pear/components.go`, `internal/pearapp/pearapp.go`
- Modify: `cmd/pear/pear_test.go` (startup check)

**Interfaces:**

- Consumes: `webui.New`/`Options`/`KeyvalSessions` (Task 1); `(*OAuthServer).BrowserRoutes` (Task 3).
- Produces: `pearapp.App.UISessions session.Store`, built in `components.go` as `webui.KeyvalSessions(kv.Namespace("ui_sessions"), 30*time.Minute)` and passed to `pearapp.New`.

- [ ] **Step 1: Write the failing test.** In `pear_test.go`, extend the existing startup check (`requireStartupHealthy`, which runs for SQLite and Postgres):
  - `GET /oauth/authorize` with no parameters returns a 4xx, not a 404 or 405, which proves it reached the Kernel.
  - `GET /ui/login/consent?request=nope` returns 400 HTML containing `"component":"Error"`.
- [ ] **Step 2: Run it to verify it fails.** Run `go test ./cmd/pear/ -run Startup`. Expected: FAIL; the consent page returns the old static `index.html` with status 200.
- [ ] **Step 3: Wire it up.**
  - In `main.go`, delete the `HandleFunc` registrations for `/oauth-callback`, `/oauth/authorize`, `/oauth/consent`, `/oauth/opensocial`, `/oauth/create-group`, `MCPAuthorizePath` and `MCPAuthorizeSubmitPath`.
  - Build `ui, err := webui.New(webui.Options{DevServer: cmd.String(fUiDevProxy), PublicDir: cmd.String(fUiPublicDir), Sessions: app.UISessions, Routes: app.OAuthServer.BrowserRoutes})`.
  - Add the flag `fUiPublicDir = "ui_public_dir"` to `flags.go`, default `/app/public`, with `getSources` like `fUiDevProxy`.
  - Mount it with `for _, p := range ui.Paths() { mux.Handle(p, ui) }`, then `mux.PathPrefix("/ui/").Handler(ui)`, at the spot where `uiHandler` is mounted today.
- [ ] **Step 4: Run the tests to verify they pass.** Run `go test ./cmd/pear/...`. Expected: PASS.
- [ ] **Step 5: Commit.**
  ```bash
  git add cmd/pear internal/pearapp
  git commit -m "pear: mount the Laravel-backed UI for /ui and browser OAuth routes"
  ```

### Task 5: pear-pages as an Inertia React app

**Files:**

- Modify: `typescript/apps/pear-pages/package.json`, `vite.config.ts`, `src/main.tsx`, `pnpm-workspace.yaml` (catalog: `@inertiajs/react`)
- Create: `src/pages/Error.tsx`, `src/pages/login/{consent,opensocial,create-group,mcp,disambiguate}.tsx`
- Delete: `index.html`, `src/router.tsx`, `src/routeTree.gen.ts`, `src/routes/**` (including `admin/*` and `login/habitat.tsx`)
- Keep: `src/components/Brand.tsx` (drop the TanStack `ErrorComponentProps` type), `ScopeAccordion.tsx`, `scopes.ts`, `scopes.test.ts`, `styles.css`
- Test: `src/pages/login/create-group.test.tsx`, `src/pages/login/mcp.test.tsx`

**Interfaces:**

- Consumes: the page props and form fields from Task 3's Interfaces block, exactly as named there.
- Produces:
  - `main.tsx` calls `createInertiaApp`, resolving `./pages/**/*.tsx` via `import.meta.glob`. Every page gets `BrandShell` as its default layout. The page title is `"<title> · Habitat"` (set with Inertia's `<Head>`).
  - The page components are listed in this table.

    | Page                                                  | Behaviour                                                                                                                                                                                                                  |
    | ----------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
    | `login/consent`                                       | Today's UI. A native `<form method="POST" action="/oauth/consent">` with hidden `request` and `_token`. The CSRF token is read from the `XSRF-TOKEN` cookie, or the form relies on `Sec-Fetch-Site`; use the hidden field. |
    | `login/opensocial`, `login/create-group`, `login/mcp` | Built on Inertia `useForm`, posting to the Task 3 endpoints with `request` included. `errors.<field>` show under their fields.                                                                                             |
    | `login/disambiguate`                                  | A native GET form to `/oauth/authorize` with hidden `request_uri` and a `disambiguation` input.                                                                                                                            |
    | `Error`                                               | Uses today's `ErrorPage` copy, driven by `error.status` and `error.message`.                                                                                                                                               |

- [ ] **Step 1: Write failing tests** with vitest and Testing Library, mocking `@inertiajs/react`'s `useForm` and `usePage`:
  - `mcp.test.tsx` `"shows the server's handle error"`: given `errors.handle = "Couldn't sign in with that handle. Check it and try again."`, that text is visible. The input's placeholder is `alice.example.com` and the button is named `Continue`.
  - `create-group.test.tsx` `"shows field errors under their fields"`: given `errors.handle = "That handle is taken. Try another one."`, the message is shown next to the handle input.
  - `create-group.test.tsx` `"locks the creator field when creatorFixed"`: the creator input is read-only and shows the `creator` prop.
- [ ] **Step 2: Run them to verify they fail.** Run `pnpm --filter pear-pages exec vitest run`. Expected: FAIL (the modules don't exist).
- [ ] **Step 3: Replace the app shell.**
  - `package.json`: add `@inertiajs/react` and remove `@tanstack/react-router`, `@tanstack/router-plugin`, `@tanstack/react-query`, `react-hook-form` and `zod` if nothing left imports them.
  - `vite.config.ts`: remove `tanstackRouter()`, keep `base: "/ui/"`, set `build: { manifest: true, rollupOptions: { input: "src/main.tsx" } }`. In `moon.yml`, change `--outDir` to `$workspaceRoot/internal/webui/public/ui`.
  - `main.tsx`: `createInertiaApp`.
- [ ] **Step 4: Port the five pages and `Error`** from `src/routes/login/*`, replacing `Route.useLoaderData()`/`fetch` with page props and forms as above. Keep all copy and layout.
- [ ] **Step 5: Run the tests to verify they pass.** Run `pnpm --filter pear-pages exec vitest run && pnpm --filter pear-pages exec tsc --noEmit`. Expected: PASS, with no type errors.
- [ ] **Step 6: Build.** Run `moon run pear-pages:build`. Expected: `internal/webui/public/ui/.vite/manifest.json` exists, with key `src/main.tsx`.
- [ ] **Step 7: Commit.**
  ```bash
  git add typescript/apps/pear-pages pnpm-workspace.yaml pnpm-lock.yaml
  git commit -m "pear-pages: render sign-in pages with Inertia props"
  ```

### Task 6: End-to-end, dev loop and docs

**Files:**

- Modify: `cmd/pear/Dockerfile` (the UI stage builds with `--outDir /app/public/ui`; drop the overlay into the Go build stage; the final stage adds `COPY --from=ui /app/public/ui /app/public/ui`; update the stage comments, which describe embedding), `docker-compose.yml` (the `pear-pages` service still runs `vite dev`; no change unless the port or base changes), `internal/webui/webui.go` package doc, `internal/oauthserver/README.md` (the session section), `typescript/apps/pear-pages/vite.config.ts` comment
- Test: `e2e/tests/groups.spec.ts` (existing; run as-is)

- [ ] **Step 1: Run the e2e member-login flow.** Run `moon run e2e:test -- tests/groups.spec.ts` (or the repo's documented e2e command). Expected: PASS without editing the harness; the placeholder, button and error strings are unchanged.
- [ ] **Step 2: Check the dev loop by hand.**
  - Run `docker compose --profile pear up`, open `https://pear.local.habitat.network/ui/login/disambiguate?request=x`, and confirm the Error page renders with Vite HMR connected (no console errors, and editing `Error.tsx` hot-reloads).
  - Run one real sign-in through `/oauth/authorize`.
- [ ] **Step 3: Update the docs and comments** listed above to describe the Kernel, `pear_session`, `oauth_flows` and the dev proxy. Keep the existing comments and add to them.
- [ ] **Step 4: Run the whole Go suite.** Run `go test ./...` from the repo root and `go test ./...` in `cmd/pear`. Expected: PASS.
- [ ] **Step 5: Commit.**
  ```bash
  git add cmd/pear/Dockerfile internal/webui internal/oauthserver/README.md typescript/apps/pear-pages/vite.config.ts
  # also run: docker build -f cmd/pear/Dockerfile . and confirm /app/public/ui/.vite/manifest.json is in the image
  git commit -m "docs: describe the Laravel-backed UI, sessions and flow state"
  ```

---

## Open questions for the user

1. **Deleting the admin and `login/habitat` pages** (Decision 9): nothing serves their endpoints today. Confirm they can go.
2. **Dependency weight:** `go.laravel.com` brings its whole module graph (gRPC, OTel exporters, the modernc SQLite driver, and more) into the root `go.mod`, even though pear imports only six packages. Accept it, or have Task 1 measure the binary-size change first?
3. **Version churn:** Laravel for Go is pre-1.0 and its upgrade notes list breaking changes in every minor release. The pin is `v0.4.0`. Upgrades are manual and should re-run the Task 1 and Task 3 suites.
