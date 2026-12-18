import { startFakeNotion } from "./server.ts";

// HOST=0.0.0.0 serves other containers (the e2e test bed).
const server = await startFakeNotion({
  port: Number(process.env.PORT ?? 4310),
  host: process.env.HOST ?? "127.0.0.1",
  client: {
    clientId: process.env.NOTION_CLIENT_ID ?? "fake-notion-client-id",
    clientSecret: process.env.NOTION_CLIENT_SECRET ?? "fake-notion-client-secret",
  },
});
console.log(`fake notion listening on ${server.url}`);
const stop = () => void server.close().then(() => process.exit(0));
process.on("SIGINT", stop);
process.on("SIGTERM", stop);
