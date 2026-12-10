import { useState } from "react";

export type ConsentServer = { name: string; description: string };

type ToolInfo = { name: string; description: string };

type ToolsState =
  | { status: "idle" }
  | { status: "loading" }
  | { status: "failed" }
  | { status: "loaded"; tools: ToolInfo[] };

type ServerChoice = {
  allowed: boolean;
  allTools: boolean;
  tools: string[];
  resources: boolean;
  prompts: boolean;
  toolList: ToolsState;
};

const DEFAULT_CHOICE: ServerChoice = {
  allowed: false,
  allTools: true,
  tools: [],
  resources: true,
  prompts: true,
  toolList: { status: "idle" },
};

// queryEscape matches Go's url.QueryEscape, which the server uses to write
// and read tool names in mcp_tool scopes: spaces are "+", and everything but
// letters, digits and "-_.~" is percent-encoded.
export function queryEscape(s: string): string {
  return encodeURIComponent(s)
    .replace(
      /[!'()*]/g,
      (c) => "%" + c.charCodeAt(0).toString(16).toUpperCase(),
    )
    .replace(/%20/g, "+");
}

// mcpScopes maps the consent choice to the mcp_* scopes to authorize. An
// unchecked server, or a custom tool pick with no tools, grants nothing.
export function mcpScopes(
  allApps: boolean,
  servers: ConsentServer[],
  choices: Record<string, ServerChoice>,
): string[] {
  if (allApps) return ["mcp_tool:*", "mcp_res:*", "mcp_prompt:*"];
  const out: string[] = [];
  for (const { name } of servers) {
    const c = choices[name] ?? DEFAULT_CHOICE;
    if (!c.allowed) continue;
    if (c.allTools) {
      out.push(`mcp_tool:${name}?tools=*`);
    } else if (c.tools.length > 0) {
      out.push(
        `mcp_tool:${name}?` +
          c.tools.map((t) => `tools=${queryEscape(t)}`).join("&"),
      );
    }
    if (c.resources) out.push(`mcp_res:${name}`);
    if (c.prompts) out.push(`mcp_prompt:${name}`);
  }
  return out;
}

// McpServerPicker is the consent choice for an MCP client: all connected
// apps, or per app the tools, resources and prompts. It renders the chosen
// mcp_* scopes as hidden "scope" form fields.
export function McpServerPicker({ servers }: { servers: ConsentServer[] }) {
  const [allApps, setAllApps] = useState(true);
  const [choices, setChoices] = useState<Record<string, ServerChoice>>({});

  const choiceOf = (name: string) => choices[name] ?? DEFAULT_CHOICE;
  const update = (name: string, patch: Partial<ServerChoice>) =>
    setChoices((prev) => ({
      ...prev,
      [name]: { ...(prev[name] ?? DEFAULT_CHOICE), ...patch },
    }));

  const loadTools = async (name: string) => {
    const status = choiceOf(name).toolList.status;
    if (status === "loading" || status === "loaded") {
      update(name, { allTools: false });
      return;
    }
    update(name, { allTools: false, toolList: { status: "loading" } });
    try {
      const res = await fetch(
        `/oauth/consent/mcp-tools?server=${encodeURIComponent(name)}`,
      );
      if (!res.ok) throw new Error(`status ${res.status}`);
      const body = (await res.json()) as { tools: ToolInfo[] };
      update(name, { toolList: { status: "loaded", tools: body.tools } });
    } catch {
      // Only the request the row is still waiting on may force All tools.
      setChoices((prev) => {
        const c = prev[name];
        if (!c || c.allTools || c.toolList.status !== "loading") {
          return {
            ...prev,
            [name]: {
              ...(c ?? DEFAULT_CHOICE),
              toolList: { status: "failed" },
            },
          };
        }
        return {
          ...prev,
          [name]: { ...c, allTools: true, toolList: { status: "failed" } },
        };
      });
    }
  };

  return (
    <div className="flex flex-col gap-3 text-sm">
      <p className="font-medium">Connected apps</p>
      <label className="flex items-center gap-2">
        <input
          type="radio"
          name="mcp-apps"
          checked={allApps}
          aria-describedby="mcp-all-apps-hint"
          onChange={() => setAllApps(true)}
        />
        All apps
      </label>
      <p
        id="mcp-all-apps-hint"
        className="-mt-2 pl-6 text-xs text-muted-foreground"
      >
        Including ones added later
      </p>
      <label className="flex items-center gap-2">
        <input
          type="radio"
          name="mcp-apps"
          checked={!allApps}
          onChange={() => setAllApps(false)}
        />
        Choose apps
      </label>
      {!allApps && (
        <div className="flex flex-col gap-3 pl-6">
          {servers.length === 0 && (
            <p className="text-xs text-muted-foreground">
              You have no connected apps in this organization.
            </p>
          )}
          {servers.map((server) => (
            <ServerRow
              key={server.name}
              server={server}
              choice={choiceOf(server.name)}
              onChange={(patch) => update(server.name, patch)}
              onChooseTools={() => void loadTools(server.name)}
            />
          ))}
        </div>
      )}
      {mcpScopes(allApps, servers, choices).map((s) => (
        <input key={s} type="hidden" name="scope" value={s} />
      ))}
    </div>
  );
}

function ServerRow({
  server,
  choice,
  onChange,
  onChooseTools,
}: {
  server: ConsentServer;
  choice: ServerChoice;
  onChange: (patch: Partial<ServerChoice>) => void;
  onChooseTools: () => void;
}) {
  const { name } = server;
  const toggleTool = (tool: string, on: boolean) =>
    onChange({
      tools: on
        ? [...choice.tools, tool]
        : choice.tools.filter((t) => t !== tool),
    });
  return (
    <fieldset className="flex flex-col gap-2" aria-label={name}>
      <label className="flex items-center gap-2 font-medium">
        <input
          type="checkbox"
          aria-label={`Allow ${name}`}
          aria-describedby={server.description ? `mcp-desc-${name}` : undefined}
          checked={choice.allowed}
          onChange={(e) => onChange({ allowed: e.target.checked })}
        />
        {name}
        {server.description && (
          <span
            id={`mcp-desc-${name}`}
            className="text-xs font-normal text-muted-foreground"
          >
            {server.description}
          </span>
        )}
      </label>
      {choice.allowed && (
        <div className="flex flex-col gap-2 pl-6">
          <div className="flex items-center gap-3">
            <span className="text-xs text-muted-foreground">Tools</span>
            <label className="flex items-center gap-1">
              <input
                type="radio"
                name={`tools-${name}`}
                checked={choice.allTools}
                onChange={() => onChange({ allTools: true })}
              />
              All tools
            </label>
            <label className="flex items-center gap-1">
              <input
                type="radio"
                name={`tools-${name}`}
                checked={!choice.allTools}
                onChange={onChooseTools}
              />
              Choose tools
            </label>
          </div>
          {choice.toolList.status === "failed" && (
            <p className="text-xs text-destructive">
              Couldn't load this app's tools
            </p>
          )}
          {choice.toolList.status === "loading" && (
            <p className="text-xs text-muted-foreground">Loading tools…</p>
          )}
          {!choice.allTools && choice.toolList.status === "loaded" && (
            <div className="flex flex-col gap-1 pl-4">
              {choice.toolList.tools.length === 0 && (
                <p className="text-xs text-muted-foreground">
                  This app has no tools.
                </p>
              )}
              {choice.toolList.tools.map((tool) => (
                <label
                  key={tool.name}
                  className="flex items-center gap-2"
                  title={tool.description}
                >
                  <input
                    type="checkbox"
                    checked={choice.tools.includes(tool.name)}
                    onChange={(e) => toggleTool(tool.name, e.target.checked)}
                  />
                  {tool.name}
                </label>
              ))}
            </div>
          )}
          <label className="flex items-center gap-2">
            <input
              type="checkbox"
              checked={choice.resources}
              onChange={(e) => onChange({ resources: e.target.checked })}
            />
            Resources
          </label>
          <label className="flex items-center gap-2">
            <input
              type="checkbox"
              checked={choice.prompts}
              onChange={(e) => onChange({ prompts: e.target.checked })}
            />
            Prompts
          </label>
        </div>
      )}
    </fieldset>
  );
}
