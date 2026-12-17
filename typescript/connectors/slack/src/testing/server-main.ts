import { startFakeSlack } from "./server.ts";

// HOST=0.0.0.0 serves other containers (the e2e test bed).
const server = await startFakeSlack({
  port: Number(process.env.PORT ?? 4100),
  host: process.env.HOST ?? "127.0.0.1",
  app: {
    clientId: process.env.SLACK_CLIENT_ID ?? "fake-client",
    clientSecret: process.env.SLACK_CLIENT_SECRET ?? "fake-client-secret",
    signingSecret: process.env.SLACK_SIGNING_SECRET ?? "fake-signing-secret",
  },
});
console.log(`fake slack listening on ${server.url}`);
const stop = () => void server.close().then(() => process.exit(0));
process.on("SIGINT", stop);
process.on("SIGTERM", stop);
