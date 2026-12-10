// A dependency-free MCP server for the scopes test (tests/mcp-scopes.spec.ts):
// stateless streamable HTTP, every POST answered with one application/json
// JSON-RPC response. It has three tools, one resource and one prompt, enough to
// tell which of them a token was granted.
import { createServer } from "node:http";

const TOOLS = [
  {
    name: "echo",
    description: "Returns its text argument.",
    inputSchema: {
      type: "object",
      properties: { text: { type: "string" } },
      required: ["text"],
    },
  },
  {
    name: "add",
    description: "Adds a and b.",
    inputSchema: {
      type: "object",
      properties: { a: { type: "number" }, b: { type: "number" } },
      required: ["a", "b"],
    },
  },
  {
    name: "delete_everything",
    description: "Pretends to delete everything.",
    inputSchema: { type: "object", properties: {} },
  },
];
const RESOURCE = {
  uri: "mock://readme",
  name: "readme",
  mimeType: "text/plain",
};
const PROMPT = {
  name: "greet",
  description: "Greets someone.",
  arguments: [{ name: "name", required: false }],
};

const text = (t) => ({ content: [{ type: "text", text: t }] });

function handle(method, params = {}) {
  switch (method) {
    case "initialize":
      return {
        protocolVersion: params.protocolVersion ?? "2025-06-18",
        capabilities: { tools: {}, resources: {}, prompts: {} },
        serverInfo: { name: "mock", version: "1.0.0" },
      };
    case "tools/list":
      return { tools: TOOLS };
    case "tools/call": {
      const args = params.arguments ?? {};
      switch (params.name) {
        case "echo":
          return text(String(args.text));
        case "add":
          return text(String(Number(args.a) + Number(args.b)));
        case "delete_everything":
          return text("deleted");
      }
      throw rpcError(-32602, `unknown tool ${params.name}`);
    }
    case "resources/list":
      return { resources: [RESOURCE] };
    case "resources/templates/list":
      return { resourceTemplates: [] };
    case "resources/read":
      if (params.uri !== RESOURCE.uri)
        throw rpcError(-32002, `unknown resource ${params.uri}`);
      return {
        contents: [
          {
            uri: RESOURCE.uri,
            mimeType: "text/plain",
            text: "Hello from mock.",
          },
        ],
      };
    case "prompts/list":
      return { prompts: [PROMPT] };
    case "prompts/get":
      if (params.name !== PROMPT.name)
        throw rpcError(-32602, `unknown prompt ${params.name}`);
      return {
        messages: [
          {
            role: "user",
            content: {
              type: "text",
              text: `Hello, ${params.arguments?.name ?? "friend"}!`,
            },
          },
        ],
      };
    case "ping":
      return {};
  }
  throw rpcError(-32601, `method not found: ${method}`);
}

function rpcError(code, message) {
  return Object.assign(new Error(message), { code });
}

function answer(msg) {
  // Notifications (no id) get no response body.
  if (msg.id === undefined) return undefined;
  try {
    return {
      jsonrpc: "2.0",
      id: msg.id,
      result: handle(msg.method, msg.params),
    };
  } catch (e) {
    return {
      jsonrpc: "2.0",
      id: msg.id,
      error: { code: e.code ?? -32603, message: e.message },
    };
  }
}

createServer(async (req, res) => {
  if (req.url !== "/mcp" || req.method !== "POST") {
    res.writeHead(req.url === "/mcp" ? 405 : 404).end();
    return;
  }
  let body = "";
  for await (const chunk of req) body += chunk;
  let parsed;
  try {
    parsed = JSON.parse(body);
  } catch {
    res.writeHead(400).end();
    return;
  }
  const batch = Array.isArray(parsed);
  const replies = (batch ? parsed : [parsed]).map(answer).filter(Boolean);
  if (replies.length === 0) {
    res.writeHead(202).end();
    return;
  }
  res.writeHead(200, { "content-type": "application/json" });
  res.end(JSON.stringify(batch ? replies : replies[0]));
}).listen(8080, () => console.log("mock mcp listening on :8080"));
