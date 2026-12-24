import { startFakeGitHub } from "./server.ts";

// HOST=0.0.0.0 serves other containers (the e2e test bed).
const server = await startFakeGitHub({
  port: Number(process.env.PORT ?? 4200),
  host: process.env.HOST ?? "127.0.0.1",
  app: {
    clientId: process.env.GITHUB_CLIENT_ID ?? "Iv1.fakeclient",
    slug: process.env.GITHUB_APP_SLUG ?? "habitat-fake",
    webhookSecret: process.env.GITHUB_WEBHOOK_SECRET ?? "fake-webhook-secret",
    setupUrl: process.env.GITHUB_SETUP_URL,
    privateKey: process.env.GITHUB_PRIVATE_KEY,
  },
});
console.log(`fake github listening on ${server.url}`);
const stop = () => void server.close().then(() => process.exit(0));
process.on("SIGINT", stop);
process.on("SIGTERM", stop);
