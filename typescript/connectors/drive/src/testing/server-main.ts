import { startFakeDrive } from "./server.ts";

// HOST=0.0.0.0 serves other containers (the e2e test bed).
const server = await startFakeDrive({
  port: Number(process.env.PORT ?? 4300),
  host: process.env.HOST ?? "127.0.0.1",
  client: {
    clientId:
      process.env.GOOGLE_CLIENT_ID ?? "fake-client.apps.googleusercontent.com",
    clientSecret: process.env.GOOGLE_CLIENT_SECRET ?? "fake-client-secret",
  },
});
console.log(`fake drive listening on ${server.url}`);
const stop = () => void server.close().then(() => process.exit(0));
process.on("SIGINT", stop);
process.on("SIGTERM", stop);
