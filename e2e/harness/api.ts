/** Thin client for reaching pear directly over plain HTTP, outside a browser. */

export class PearApi {
  /** @param address host:port pear listens on (plain HTTP). */
  constructor(readonly address: string) {}

  get baseUrl() {
    return `http://${this.address}`;
  }

  get(path: string): Promise<Response> {
    return fetch(`${this.baseUrl}${path}`);
  }

  /** Fetches a path with a Host header, to hit pear's host-routed endpoints (DID docs, handles). */
  async getAsHost(host: string, path: string): Promise<Response> {
    // fetch() forbids overriding Host, so go through node:http.
    const { request } = await import("node:http");
    const url = new URL(path, this.baseUrl);
    return new Promise((resolve, reject) => {
      const req = request(
        {
          host: url.hostname,
          port: url.port,
          path: url.pathname,
          headers: { host },
        },
        (res) => {
          const chunks: Buffer[] = [];
          res.on("data", (c: Buffer) => chunks.push(c));
          res.on("end", () =>
            resolve(
              new Response(Buffer.concat(chunks), {
                status: res.statusCode,
                headers: res.headers as Record<string, string>,
              }),
            ),
          );
        },
      );
      req.on("error", reject);
      req.end();
    });
  }
}
