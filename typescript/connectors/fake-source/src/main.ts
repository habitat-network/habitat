import { startFakeSource } from "./server.ts";

const port = Number(process.env.PORT ?? 4000);
const src = await startFakeSource({ port });
console.log(`fake source listening on ${src.url}`);
const stop = () => { void src.close().then(() => process.exit(0)); };
process.on("SIGINT", stop);
process.on("SIGTERM", stop);
