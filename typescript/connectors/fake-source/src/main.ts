import { startFakeSource } from "./server.ts";

const port = Number(process.env.PORT ?? 4000);
// HOST=0.0.0.0 serves other containers (the e2e test bed); the default is loopback only.
const src = await startFakeSource({ port, host: process.env.HOST ?? "127.0.0.1" });
console.log(`fake source listening on ${src.url}`);
const stop = () => { void src.close().then(() => process.exit(0)); };
process.on("SIGINT", stop);
process.on("SIGTERM", stop);
