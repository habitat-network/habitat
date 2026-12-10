import { useState } from "react";
import {
  Checkbox,
  Field,
  FieldContent,
  FieldDescription,
  FieldLabel,
  FieldLegend,
  FieldSet,
  RadioGroup,
  RadioGroupItem,
} from "internal/components/ui";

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
    <FieldSet className="gap-3">
      <FieldLegend variant="label" className="mb-2">
        Connected apps
      </FieldLegend>
      <RadioGroup
        value={allApps ? "all" : "choose"}
        onValueChange={(v) => setAllApps(v === "all")}
      >
        <Field orientation="horizontal">
          <RadioGroupItem value="all" />
          <FieldContent>
            <FieldLabel>All apps</FieldLabel>
            <FieldDescription>Including ones added later</FieldDescription>
          </FieldContent>
        </Field>
        <Field orientation="horizontal">
          <RadioGroupItem value="choose" />
          <FieldLabel>Choose apps</FieldLabel>
        </Field>
      </RadioGroup>
      {!allApps && (
        <div className="flex flex-col gap-4 pl-6">
          {servers.length === 0 && (
            <FieldDescription>
              You have no connected apps in this organization.
            </FieldDescription>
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
    </FieldSet>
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
    <FieldSet className="gap-3" aria-label={name}>
      <Field orientation="horizontal">
        <Checkbox
          aria-label={`Allow ${name}`}
          checked={choice.allowed}
          onCheckedChange={(allowed) => onChange({ allowed })}
        />
        <FieldContent>
          <FieldLabel>{name}</FieldLabel>
          {server.description && (
            <FieldDescription>{server.description}</FieldDescription>
          )}
        </FieldContent>
      </Field>
      {choice.allowed && (
        <div className="flex flex-col gap-3 pl-6">
          <RadioGroup
            className="flex flex-wrap gap-4"
            value={choice.allTools ? "all" : "choose"}
            onValueChange={(v) =>
              v === "all" ? onChange({ allTools: true }) : onChooseTools()
            }
          >
            <Field orientation="horizontal" className="w-auto">
              <RadioGroupItem value="all" />
              <FieldLabel className="font-normal">All tools</FieldLabel>
            </Field>
            <Field orientation="horizontal" className="w-auto">
              <RadioGroupItem value="choose" />
              <FieldLabel className="font-normal">Choose tools</FieldLabel>
            </Field>
          </RadioGroup>
          {choice.toolList.status === "failed" && (
            <FieldDescription className="text-destructive">
              Couldn't load this app's tools
            </FieldDescription>
          )}
          {choice.toolList.status === "loading" && (
            <FieldDescription>Loading tools…</FieldDescription>
          )}
          {!choice.allTools && choice.toolList.status === "loaded" && (
            <div className="flex flex-col gap-2 pl-6">
              {choice.toolList.tools.length === 0 && (
                <FieldDescription>This app has no tools.</FieldDescription>
              )}
              {choice.toolList.tools.map((tool) => (
                <Field
                  key={tool.name}
                  orientation="horizontal"
                  title={tool.description}
                >
                  <Checkbox
                    checked={choice.tools.includes(tool.name)}
                    onCheckedChange={(on) => toggleTool(tool.name, on)}
                  />
                  <FieldLabel className="font-normal">{tool.name}</FieldLabel>
                </Field>
              ))}
            </div>
          )}
          <Field orientation="horizontal">
            <Checkbox
              checked={choice.resources}
              onCheckedChange={(resources) => onChange({ resources })}
            />
            <FieldLabel className="font-normal">Resources</FieldLabel>
          </Field>
          <Field orientation="horizontal">
            <Checkbox
              checked={choice.prompts}
              onCheckedChange={(prompts) => onChange({ prompts })}
            />
            <FieldLabel className="font-normal">Prompts</FieldLabel>
          </Field>
        </div>
      )}
    </FieldSet>
  );
}
