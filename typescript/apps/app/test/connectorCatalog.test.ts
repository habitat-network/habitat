import { describe, expect, it } from "vitest";
import {
  ALL_CONNECTORS,
  connectorClientScope,
  connectorScopes,
  connectorSpec,
  type ConnectorId,
  covers,
  coversAll,
  enabledConnectors,
  grantedCredentials,
  keepPrevious,
} from "@/server/connectors/catalog";

const slack = enabledConnectors("slack")[0]!;
const both = enabledConnectors("slack, reference");

describe("enabledConnectors", () => {
  it("reads the list, ignoring blanks and unknown names", () => {
    expect(
      enabledConnectors(" slack ,, nope,reference").map((c) => c.id),
    ).toEqual(["slack", "reference"]);
    expect(enabledConnectors("")).toEqual([]);
  });

  it("asks GitHub for its own App's installation through github.com", () => {
    expect(connectorScopes(enabledConnectors("github"))).toEqual([
      "credential:github.com?action=proxy&action=verify",
    ]);
  });

  it("asks Drive only to proxy: its changes are polled", () => {
    expect(connectorScopes(enabledConnectors("drive"))).toEqual([
      "credential:drive.google.com?action=proxy",
    ]);
  });

  it("lists Gong, and asks it only to proxy: it is polled", () => {
    const [gong] = enabledConnectors("gong");
    expect(gong).toEqual({
      id: "gong",
      name: "Gong",
      provider: "gong.io",
      actions: ["proxy"],
      relations: true,
    });
    expect(connectorScopes([gong!])).toEqual([
      "credential:gong.io?action=proxy",
    ]);
  });
});

describe("the Salesforce connector in the catalog", () => {
  it("asks only to proxy, and reads with members' connections", () => {
    const [salesforce] = enabledConnectors("salesforce");
    expect(salesforce).toEqual({
      id: "salesforce",
      name: "Salesforce",
      provider: "salesforce.com",
      actions: ["proxy"],
      memberConnections: true,
    });
    expect(connectorScopes([salesforce!])).toEqual([
      "credential:salesforce.com?action=proxy",
    ]);
  });
});

describe("connectorScopes", () => {
  it("asks for each connector's provider and actions", () => {
    expect(connectorScopes(both)).toEqual([
      "credential:slack.com?action=proxy&action=verify",
      "credential:fakechat.test?action=proxy&action=verify",
    ]);
  });
});

describe("grantedCredentials", () => {
  it("joins the actions granted for a provider, in one entry or several", () => {
    const granted = grantedCredentials(
      "atproto credential:slack.com?action=proxy rpc:x?aud=* credential:slack.com?action=verify&connection=c1",
    );
    expect(granted.get("slack.com")).toEqual(new Set(["proxy", "verify"]));
  });

  it("treats a credential scope with no action as proxy", () => {
    expect(grantedCredentials("credential:slack.com").get("slack.com")).toEqual(
      new Set(["proxy"]),
    );
  });

  it("is empty for a scope with no credential entries", () => {
    expect(grantedCredentials("atproto include:x").size).toBe(0);
    expect(grantedCredentials(undefined).size).toBe(0);
  });
});

describe("covers", () => {
  it("needs every action the connector asks for", () => {
    expect(
      covers("credential:slack.com?action=proxy&action=verify", slack),
    ).toBe(true);
    expect(covers("credential:slack.com?action=proxy", slack)).toBe(false);
    expect(
      covers("credential:fakechat.test?action=proxy&action=verify", slack),
    ).toBe(false);
  });
});

describe("keepPrevious", () => {
  const full =
    "atproto credential:slack.com?action=proxy&action=verify credential:fakechat.test?action=proxy&action=verify";

  it("keeps a session that runs a connector the new one can't", () => {
    expect(
      keepPrevious(
        full,
        "atproto credential:slack.com?action=proxy&action=verify",
        both,
      ),
    ).toEqual(["reference"]);
  });

  it("replaces it when the new one runs at least as much", () => {
    expect(keepPrevious(full, full, both)).toEqual([]);
    expect(keepPrevious("atproto", full, both)).toEqual([]);
    expect(keepPrevious(undefined, "atproto", both)).toEqual([]);
  });
});

const RELATIONS = [
  "listRelations",
  "setUserRelation",
  "setSpaceRelation",
  "deleteRelation",
].map((m) => `rpc:network.habitat.relationship.${m}?aud=*`);

describe("connectorClientScope", () => {
  it("asks for its own set, the members and its own credential", () => {
    expect(connectorClientScope(connectorSpec("slack")).split(" ")).toEqual([
      "atproto",
      "include:network.habitat.connector.slack.auth",
      "space:org.atgrp.members?authority=*&action=read",
      "space:network.habitat.metadata?authority=*&action=read",
      "credential:slack.com?action=proxy&action=verify",
    ]);
  });

  it.each(["github", "drive", "notion", "gong"] as const)(
    "lets %s set relations",
    (id) => {
      const scopes = connectorClientScope(connectorSpec(id)).split(" ");
      expect(scopes.slice(4, -1)).toEqual(RELATIONS);
      expect(scopes.at(-1)).toMatch(/^credential:/);
    },
  );

  it.each(["slack", "salesforce", "reference"] as const)(
    "gives %s no relation methods",
    (id) => {
      expect(connectorClientScope(connectorSpec(id))).not.toContain("rpc:");
    },
  );
});

describe("coversAll", () => {
  const spec = connectorSpec("slack");
  const asked = connectorClientScope(spec);

  it("accepts exactly what was asked", () => {
    expect(coversAll(asked, spec)).toBe(true);
  });

  it("accepts a credential scope limited to a picked connection", () => {
    expect(coversAll(`${asked}&connection=c1`, spec)).toBe(true);
  });

  it("needs the permission set", () => {
    const without = asked.replace(
      "include:network.habitat.connector.slack.auth ",
      "",
    );
    expect(coversAll(without, spec)).toBe(false);
  });

  it("needs every credential action", () => {
    expect(coversAll(asked.replace("&action=verify", ""), spec)).toBe(false);
  });

  it("needs a session", () => {
    expect(coversAll(undefined, spec)).toBe(false);
  });
});

interface Lexicon {
  id: string;
  defs: {
    main?: {
      type: string;
      collections: string[];
      permissions: {
        resource: string;
        spaceType: string;
        collection: string[];
      }[];
    };
  };
}

const lexicons = import.meta.glob<Lexicon>(
  "../../../../lexicons/network/habitat/connector/*/*.json",
  { eager: true, import: "default" },
);

const connectorLexicons = (id: ConnectorId) =>
  Object.entries(lexicons)
    .filter(([path]) => path.includes(`/connector/${id}/`))
    .map(([, doc]) => doc);

// spaceLexicons is the space types a connector's lexicons declare, each with
// the collections its space holds.
const spaceLexicons = (id: ConnectorId): Record<string, string[]> =>
  Object.fromEntries(
    connectorLexicons(id)
      .filter((doc) => doc.defs.main?.type === "space")
      .map((doc) => [doc.id, doc.defs.main!.collections]),
  );

// GitHub and Drive publish no space lexicons.
function unpublished(
  id: ConnectorId,
  spaces: Record<string, string[]>,
): Record<string, string[]> {
  const nsid = (name: string) => `network.habitat.connector.${id}.${name}`;
  return Object.fromEntries(
    Object.entries(spaces).map(([type, collections]) => [
      nsid(type),
      collections.map(nsid),
    ]),
  );
}

const SPACES: Record<ConnectorId, Record<string, string[]> | null> = {
  slack: null,
  notion: null,
  gong: null,
  salesforce: null,
  reference: null,
  github: unpublished("github", {
    repo: ["repository", "issue", "pull", "comment"],
    team: ["team"],
    identities: ["identity"],
  }),
  drive: unpublished("drive", {
    drive: ["drive", "file"],
    folder: ["folder", "file"],
    file: ["file"],
    group: ["group"],
    identities: ["identity"],
  }),
};

describe.each(ALL_CONNECTORS.map((c) => c.id))(
  "the %s permission set",
  (id) => {
    const nsid = `network.habitat.connector.${id}.auth`;
    const load = () => {
      const doc = connectorLexicons(id).find((d) => d.id === nsid);
      expect(doc, `${id}/auth.json`).toBeDefined();
      return doc!;
    };

    it("grants everything on exactly the connector's space types", () => {
      const doc = load();
      expect(doc.id).toBe(nsid);
      expect(doc.defs.main!.type).toBe("permission-set");
      const spaces = SPACES[id] ?? spaceLexicons(id);
      const byType = (a: { spaceType: string }, b: { spaceType: string }) =>
        a.spaceType.localeCompare(b.spaceType);
      expect([...doc.defs.main!.permissions].sort(byType)).toEqual(
        Object.entries(spaces)
          .map(([spaceType, collection]) => ({
            type: "permission",
            resource: "space",
            spaceType,
            authority: "*",
            collection,
            action: ["read", "create", "update", "delete"],
            manage: ["create", "update", "delete"],
          }))
          .sort(byType),
      );
    });

    it("names nothing outside the connector's namespace", () => {
      const prefix = `network.habitat.connector.${id}.`;
      for (const p of load().defs.main!.permissions) {
        for (const name of [p.spaceType, ...p.collection]) {
          expect(name.startsWith(prefix), name).toBe(true);
        }
      }
    });
  },
);
