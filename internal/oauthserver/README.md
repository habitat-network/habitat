# Habitat OAuth Server/Provider

Habitat uses a user's atproto PDS as an identity provider to provide a brokered OAuth server to client apps.

### Terminology

1. **User**: the user of the App that has data and permissions stored in Habitat and an identity stored in their PDS.
1. **App**: the app that wants to use Habitat to access user data. It is the "client" in the Habitat OAuth Flow
1. **Habitat**: the Habitat server that authenticates users and authorizes apps. It is the "server" in the Habitat OAuth Flow and the "client" in the PDS OAuth Flow
1. **Habitat OAuth Flow**: the authentication flow between App and Habitat
1. **Habitat Token**: the information needed by the App to make authenticated requests to Habitat
1. **PDS**: the user's atproto PDS that is pointed to by their DID document. It is the "server" in the PDS OAuth flow
1. **PDS OAuth Flow**: the authentication flow between Habitat and Atproto
1. **PDS Token**: the information needed by Habitat to make authenticated requests to the PDS (access token + refresh token)

## Authentication Flow

`internal/authorize` serves the part a browser visits, and its README describes those steps:

1. App issues an `/authorize` request beginning Habitat OAuth Flow
2. Habitat begins PDS OAuth Flow
3. User authenticates with PDS
4. Habitat completes the PDS OAuth Flow, and the user approves the App's request

For it, this package reads the App's request (`OpenRequest`) and ends it (`Approve` or `Refuse`). `internal/authorize` keeps the request in between, as the parameters `Request.Form` returns, and `ReplayRequest` validates them again whenever it is needed. What this package needs to know from the rest of pear, it asks through `Hooks`.

It keeps only the requests Apps push to `/oauth/par`, for 10 minutes, as the parameters that were validated without the App's credentials. A pushed request can be opened once.

A request comes through one of two doors, the atproto endpoints or the MCP ones. The door decides which issuer answers it, what its tokens are for and which type they have: `Bearer` for MCP, `DPoP` for atproto. A client registered with pear always counts as an MCP client.

### 5. App issues a `/token` request

The App now calls the `/oauth/token` endpoint to receive a Habitat Token.
Habitat looks up the request the authorization code stands for and responds with an access token, which lasts 15 minutes, and a refresh token, which lasts 30 days.
If the App names a redirect URI, it must be the one its request named, or it gets `invalid_grant` and can try again with the right one. It may leave it out, as OAuth 2.1 does.

What a code or refresh token stands for is stored as a `grant`. A code and every refresh token that comes from it hold the same request ID, door and start of the session. A record from before those were stored gets them the first time it is used, with its own signature as the ID.

A code and a refresh token each work once. Of two requests at once, one gets tokens and the other an error. A used code or refresh token leaves a marker, and using it again signs the App out: the request ID is marked as revoked, and no refresh token with it works any more. An access token that was already issued lasts until it expires. A second use of a refresh token within a minute of the first is only refused, since an App may refresh from two places at once.

An App that signs its requests sends an assertion with each one, here and to `/oauth/par`, and so does a service that gets tokens for itself (the JWT bearer grant). An assertion works once, and must expire within 24 hours, since pear remembers it until then. It has at most 16 KiB and no key in its header, and an RSA key has at most 8192 bits: anyone can publish a client, and larger ones would keep pear busy. If a service's request carries a client assertion too, both must be good.

A session belongs to the key its App signed the first token request with. A request signed with another key, or with none, gets `invalid_grant`, and the person must sign in again. An App may rename its keys or move them to a `jwks_uri`, since a key is known by its thumbprint. A session from before keys were stored takes the first one it is used with.

### 6. App can now make authenticated resource requests to Habitat

Whenever Habitat receives a request for some resource, it can validate the attached Habitat Token to learn who it is for.
For someone who signed in through their PDS, Habitat can then use the PDS Token it keeps to make authenticated requests to the PDS.

Tokens for MCP also carry an audience, `<origin>/mcp` or `<origin>/mcp/<org DID>`.
`/mcp` logs, but doesn't yet refuse, tokens without a matching one.
