// A stand-in for the public Jetstream that jetstream-spaces follows for
// account lifecycle events (--public-jetstream-url in compose.yaml). The test
// bed's accounts have no such events, but the daemon doesn't serve until its
// account stream is connected, and the test bed has no internet. So this
// accepts the subscription (network.bsky.jetstream.subscribeEvents) and never
// sends an event. Plain node, no dependencies: it answers the WebSocket
// handshake and the control frames (ping, close) itself.
import { createHash } from "node:crypto";
import { createServer } from "node:http";

const server = createServer((_req, res) => {
  res.writeHead(404, { "content-type": "application/json" });
  res.end('{"error":"NotFound"}');
});

server.on("upgrade", (req, socket) => {
  const key = req.headers["sec-websocket-key"];
  if (
    !req.url.startsWith("/xrpc/network.bsky.jetstream.subscribeEvents") ||
    !key
  ) {
    socket.end("HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n");
    return;
  }
  const accept = createHash("sha1")
    .update(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")
    .digest("base64");
  socket.write(
    "HTTP/1.1 101 Switching Protocols\r\n" +
      "Upgrade: websocket\r\nConnection: Upgrade\r\n" +
      `Sec-WebSocket-Accept: ${accept}\r\n` +
      "Sec-WebSocket-Protocol: xrpc.v1.json\r\n\r\n",
  );
  let buf = Buffer.alloc(0);
  socket.on("data", (chunk) => {
    buf = Buffer.concat([buf, chunk]);
    for (;;) {
      if (buf.length < 2) return;
      const opcode = buf[0] & 0x0f;
      let len = buf[1] & 0x7f;
      let offset = 2;
      if (len === 126) {
        if (buf.length < 4) return;
        len = buf.readUInt16BE(2);
        offset = 4;
      } else if (len === 127) {
        if (buf.length < 10) return;
        len = Number(buf.readBigUInt64BE(2));
        offset = 10;
      }
      // Client frames are always masked.
      if (buf.length < offset + 4 + len) return;
      const mask = buf.subarray(offset, offset + 4);
      const payload = Buffer.from(buf.subarray(offset + 4, offset + 4 + len));
      for (let i = 0; i < payload.length; i++) payload[i] ^= mask[i % 4];
      buf = buf.subarray(offset + 4 + len);
      if (opcode === 0x9) socket.write(frame(0xa, payload)); // ping -> pong
      if (opcode === 0x8) {
        socket.end(frame(0x8, payload)); // close -> close
        return;
      }
    }
  });
  socket.on("error", () => socket.destroy());
});

// Unmasked server frame; control payloads are at most 125 bytes.
function frame(opcode, payload) {
  return Buffer.concat([Buffer.from([0x80 | opcode, payload.length]), payload]);
}

server.listen(8080);
