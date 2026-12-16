// TLS front for the pear-only connector test bed. Pear speaks plain HTTP but
// builds https://<domain> URLs, and group DIDs are did:web hosts under the
// domain, so every name under it must answer over HTTPS. Serves e2e/certs
// (habitat-e2e.dev, *.habitat-e2e.dev) on TLS_PORT and forwards to pear,
// keeping the Host header so pear's host routing (DID documents) works.
//
//   PEAR_PORT=8000 TLS_PORT=443 node tls-front.mjs
import { readFileSync } from "node:fs";
import { createServer } from "node:https";
import { request } from "node:http";
import path from "node:path";
import { fileURLToPath } from "node:url";

const certs = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  "../../../e2e/certs",
);
const pearPort = Number(process.env.PEAR_PORT ?? 8000);
const tlsPort = Number(process.env.TLS_PORT ?? 443);

createServer(
  {
    cert: readFileSync(path.join(certs, "cert.pem")),
    key: readFileSync(path.join(certs, "key.pem")),
  },
  (req, res) => {
    const upstream = request(
      {
        host: "127.0.0.1",
        port: pearPort,
        method: req.method,
        path: req.url,
        headers: { ...req.headers, "x-forwarded-proto": "https" },
      },
      (up) => {
        res.writeHead(up.statusCode ?? 502, up.headers);
        up.pipe(res);
      },
    );
    upstream.on("error", (err) => {
      res.writeHead(502, { "content-type": "text/plain" });
      res.end(`tls-front: ${err.message}`);
    });
    req.pipe(upstream);
  },
).listen(tlsPort, () => console.log(`tls-front :${tlsPort} -> pear :${pearPort}`));
