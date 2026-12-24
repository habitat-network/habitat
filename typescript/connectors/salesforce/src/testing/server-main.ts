import { startFakeSalesforce } from "./server.ts";

// HOST=0.0.0.0 serves other containers (the e2e test bed).
const server = await startFakeSalesforce({
  port: Number(process.env.PORT ?? 4330),
  host: process.env.HOST ?? "127.0.0.1",
  client: {
    clientId: process.env.SALESFORCE_CLIENT_ID ?? "fake-salesforce-client-id",
    clientSecret: process.env.SALESFORCE_CLIENT_SECRET ?? "fake-salesforce-client-secret",
  },
});
console.log(`fake salesforce listening on ${server.url}`);
const stop = () => void server.close().then(() => process.exit(0));
process.on("SIGINT", stop);
process.on("SIGTERM", stop);
