# The app on plain workerd

`Dockerfile` builds the image customers run themselves,
`ghcr.io/habitat-network/app`: the app's production build on
[workerd](https://github.com/cloudflare/workerd), the runtime behind Cloudflare
Workers. It is released together with pear, and
[pear's self-hosting guide](../../../../build/debian/pear/README.md#the-habitat-app)
covers how to run it. The e2e test bed runs this same image.

## How it works

- `build.mjs` turns the build's `wrangler.json` into workerd's own config. A
  `wrangler.json` can't bind the loader Apps run on, or allow requests to
  private addresses.
- `entry.js` wraps the app: it checks the settings, applies the D1 migrations
  in `drizzle/` before the first request, and answers `/health`.
- Everything the app stores is in `/data`: one directory per Durable Object
  class, and one for D1.

The container runs as UID 65532 and works with a read-only root file system. A
bind mount for `/data` must be writable by that user.

`SSL_CERT_FILE` names a bundle of CAs to trust instead of the image's, for a
pear behind a private CA.

## Limits

- **A deployed App can block the server.** Cloudflare stops an App after 1
  second of CPU time. Self-hosted workerd ignores that limit, so an App stuck
  in a loop stops the whole app answering until the container is restarted.
- **workerd isn't a hardened sandbox.** Apps have no network and no access to
  the app's data, but Cloudflare advises
  [a virtual machine](https://github.com/cloudflare/workerd#security) for code
  you don't trust.
- **One container per volume.** Never point two at the same `/data`. An upgrade
  is a short outage.
- **D1, static assets and the App loader are experimental** in self-hosted
  workerd. Its version is pinned in `Dockerfile`; the e2e tests check an upgrade.
- **Handle suggestions ask `pear.habitat.network`** about people Bluesky's
  public API doesn't know. The browser code has the address built in: build your
  own image with `--build-arg VITE_HABITAT_DOMAIN=pear.example.com` to change it.
