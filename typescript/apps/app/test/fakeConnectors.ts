// Test stand-in for the service that runs the connectors, behind the fake
// PDSes of fakeXrpc: a call that names it in Atproto-Proxy is answered from
// `answers`, by NSID. Every request is kept, whoever it was for.

import type { DidString } from "@atproto/syntax";
import { env } from "cloudflare:workers";
import { Effect, Layer } from "effect";
import { HabitatError } from "@/server/effect/errors";
import { AppEnv } from "@/server/effect/services";
import { GroupAccess } from "@/server/group/access";
import { ADMIN_ROLE, fakeGroupAccess, MEMBER_ROLE, nsidOf } from "./fakeGroup";
import { fakeXrpc, type FakeRequest } from "./fakeXrpc";

export const ORG = "did:web:org.example" as DidString;
export const ADMIN = "did:plc:admin" as DidString;
export const MEMBER = "did:plc:member" as DidString;

export const CONNECTORS_URL = "https://connectors.example";
const SERVICE = "did:web:connectors.example#habitat_connectors";
const APP_URL = "https://app.example";

type Answer = object | ((req: FakeRequest) => Response | Promise<Response>);

export const refuse =
  (error: string, status = 400, message = error) =>
  () =>
    Response.json({ error, message }, { status });

// done answers a method that has no output.
export const done = () => new Response(null, { status: 200 });

export const paramsOf = (req: FakeRequest) =>
  Object.fromEntries(new URL(req.path, "https://pds.test").searchParams);

export class FakeConnectors {
  requests: FakeRequest[] = [];
  // Answers of the service, by the end of the NSID (list, gong.getStatus).
  answers: Record<string, Answer> = {};
  // Answers of pear itself, by the whole NSID.
  pear: Record<string, Answer> = {
    "network.habitat.credential.listProviders": { providers: [] },
    "network.habitat.credential.listConnections": { connections: [] },
  };

  // Whether pear fails to tell anyone's roles in the group.
  rolesFail = false;

  private handle = async (req: FakeRequest): Promise<Response> => {
    this.requests.push(req);
    const nsid = nsidOf(req);
    const answer = this.isOurs(req)
      ? this.answers[nsid.replace("network.habitat.connector.", "")]
      : this.pear[nsid];
    if (!answer) return refuse("MethodNotImplemented", 501, nsid)();
    return typeof answer === "function" ? answer(req) : Response.json(answer);
  };

  private isOurs = ({ init }: FakeRequest) =>
    new Headers(init.headers).get("atproto-proxy") === SERVICE;

  // What the service was asked, in order, and as whom.
  get asked() {
    return this.requests.filter(this.isOurs).map((req) => ({
      method: nsidOf(req).replace("network.habitat.connector.", ""),
      as: `${req.as} ${req.did}`,
      input: req.init.body ? JSON.parse(String(req.init.body)) : paramsOf(req),
    }));
  }

  layer = (vars: Partial<Record<keyof Env, string>> = {}) =>
    Layer.mergeAll(
      fakeXrpc(this.handle),
      this.rolesFail
        ? Layer.succeed(GroupAccess, {
            access: () =>
              Effect.fail(
                new HabitatError({
                  nsid: "com.atproto.space.listRecords",
                  status: 400,
                  error: "SpaceNotFound",
                  message: "pear: SpaceNotFound",
                  detail: "pear: no such space",
                }),
              ),
          } as never)
        : fakeGroupAccess({
            roles: [ADMIN_ROLE, MEMBER_ROLE],
            memberships: [
              { rkey: ADMIN, value: { roles: ["admin", "member"] } },
              { rkey: MEMBER, value: { roles: ["member"] } },
            ],
          }),
      Layer.succeed(AppEnv, {
        ...env,
        APP_BASE_URL: APP_URL,
        APP_HABITAT_URL: "https://pear.example",
        APP_CONNECTORS_URL: CONNECTORS_URL,
        ...vars,
      } as unknown as Env),
    );
}
