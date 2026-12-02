import {
  type AuthManager,
  acceptCommitMacHeaders,
  acceptRecordMacHeaders,
} from "internal";
import {
  xrpc,
  XrpcResponseError,
  type DidString,
  type NsidString,
  type SpaceRefString,
} from "@atproto/lex";
import { SpaceRef } from "@atproto/syntax";
import { queryOptions, type QueryClient } from "@tanstack/react-query";
import { com } from "api";
import { spaceAgent, spaceCredentialQueryOptions } from "./spaceCredential";

export type SpaceView =
  com.atproto.space.listSpaces.$OutputBody["spaces"][number];

export type Repo = Extract<
  com.atproto.space.listWriters.$OutputBody["repos"][number],
  { $type: "com.atproto.space.defs#repoWrite" }
>;

export type SpaceRecord =
  com.atproto.space.listRecords.$OutputBody["records"][number];

export type Member =
  com.atproto.memberspace.listMembers.$OutputBody["members"][number];

// listRecords is paginated (default 50, max 1000 per page); the other list
// lexicons declare limit/cursor but the space host does not paginate them yet.

type ListRecordsParams = Omit<
  com.atproto.space.listRecords.$Params,
  "limit" | "cursor" | "excludeValues"
> & { excludeValues?: boolean };

// listAllRecords follows listRecords cursors until the repo is exhausted.
export async function listAllRecords(
  agent: Parameters<typeof xrpc>[0],
  params: ListRecordsParams,
): Promise<SpaceRecord[]> {
  const records: SpaceRecord[] = [];
  let cursor: string | undefined;
  do {
    const response = await xrpc(agent, com.atproto.space.listRecords.main, {
      validateResponse: false,
      params: { ...params, limit: 1000, cursor },
    });
    records.push(...response.body.records);
    cursor = response.body.cursor;
  } while (cursor);
  return records;
}

// Mutations invalidate these queries and then call router.invalidate(). The
// loaders read through fetchQuery, which refetches an invalidated query, so
// re-running the loader is what puts the request on the wire.

// SpacesFilter narrows a listing to one owner and/or one space type. Both are
// applied server-side by listSpaces; an empty filter lists everything the
// calling user participates in.
export interface SpacesFilter {
  did?: string;
  spaceType?: string;
}

// spacesListQueryOptions lists the spaces the calling user participates in,
// optionally narrowed by owner DID and/or type. Each filter combination is
// cached under its own key.
export function spacesListQueryOptions(
  authManager: AuthManager,
  filter: SpacesFilter = {},
) {
  return queryOptions({
    queryKey: ["listSpaces", filter.did ?? null, filter.spaceType ?? null],
    queryFn: async (): Promise<SpaceView[]> => {
      const response = await xrpc(
        authManager,
        com.atproto.space.listSpaces.main,
        {
          validateResponse: false,
          params: {
            spaceDid: filter.did as DidString | undefined,
            spaceType: filter.spaceType as NsidString | undefined,
          },
        },
      );
      return response.body.spaces;
    },
  });
}

// spaceReposQueryOptions lists the repos holding data in a space — the space's
// members, from the authority's point of view. Read via a space credential
// (see spaceCredentialQueryOptions), routed to the space's own resolved host.
export function spaceReposQueryOptions(
  space: string,
  authManager: AuthManager,
  queryClient: QueryClient,
) {
  return queryOptions({
    queryKey: ["listWriters", space],
    queryFn: async (): Promise<Repo[]> => {
      const cred = await queryClient.fetchQuery(
        spaceCredentialQueryOptions(space, authManager),
      );
      const response = await xrpc(
        spaceAgent(cred),
        com.atproto.space.listWriters.main,
        {
          validateResponse: false,
          params: { space: space as SpaceRefString },
        },
      );
      // Repos the authority removed are no longer writers.
      return response.body.repos.filter(
        (repo): repo is Repo =>
          repo.$type === "com.atproto.space.defs#repoWrite",
      );
    },
  });
}

// SpaceCommit is the decoded shape of com.atproto.space.defs#commit.
// xrpc already runs responses through lex decoding, so byte fields arrive as
// Uint8Array, matching the generated lexicon type.
export interface SpaceCommit {
  ver: number;
  repo: string;
  space: string;
  rev: string;
  data: Uint8Array;
}

// spaceLatestCommitQueryOptions fetches the commit over a repo's
// current state in a space. A repo that holds no records has no commit
// and the host answers RepoNotFound, which is a normal state here rather than
// an error, so it resolves to null. Read via a space credential (see
// spaceCredentialQueryOptions), routed to the space's own resolved host.
export function spaceLatestCommitQueryOptions(
  space: string,
  repo: string,
  authManager: AuthManager,
  queryClient: QueryClient,
) {
  return queryOptions({
    queryKey: ["getLatestCommit", space, repo],
    queryFn: async (): Promise<SpaceCommit | null> => {
      try {
        const cred = await queryClient.fetchQuery(
          spaceCredentialQueryOptions(space, authManager),
        );
        const response = await xrpc(
          spaceAgent(cred),
          com.atproto.space.getLatestCommit.main,
          {
            validateResponse: false,
            params: { space: space as SpaceRefString, repo: repo as DidString },
            // Required with a space credential; the MAC it requests is not
            // checked here (see acceptCommitMacHeaders).
            headers: await acceptCommitMacHeaders(),
          },
        );
        return response.body.commit ?? null;
      } catch (err) {
        if (err instanceof XrpcResponseError && err.error === "RepoNotFound") {
          return null;
        }
        throw err;
      }
    },
  });
}

// spaceMembersQueryOptions lists a space's member list — the DIDs granted read
// access. This is the space's ACL, which is broader than the writer set
// listWriters returns: a member who has never written data has no repo.
// The canonical com.atproto.memberspace.listMembers member type carries read
// and write access, but the host has not grown those yet and still answers
// with { did } only, so the response is taken unvalidated. Relax when the
// host starts returning read/write.
//
// Only memberspace-policy spaces have a member list. A space under another
// policy (e.g. the relationspace spaces the spaces page creates, whose access
// comes from userRelation/spaceRelation records) has none to ask for, which
// resolves to null here. The member list is the space authority's to see
// (proposal 0016), so it also resolves to null for a viewer who isn't the
// authority.
export function spaceMembersQueryOptions(
  space: string,
  authManager: AuthManager,
) {
  return queryOptions({
    queryKey: ["listMembers", space],
    queryFn: async (): Promise<Member[] | null> => {
      if (SpaceRef.for(space).spaceDid !== authManager.did) {
        return null;
      }
      const { body: described } = await xrpc(
        authManager,
        com.atproto.space.getSpace.main,
        { params: { space: space as SpaceRefString }, validateResponse: false },
      );
      if (described.policy.$type !== "com.atproto.memberspace.policy") {
        return null;
      }
      const response = await xrpc(
        authManager,
        com.atproto.memberspace.listMembers.main,
        {
          params: { space: space as SpaceRefString },
          validateResponse: false,
        },
      );
      return response.body.members;
    },
  });
}

// spaceRecordsQueryOptions lists one member's records in a space. Values are
// excluded: the member page only groups records by collection, and each
// record's body is fetched on demand by the record page. Read via a space
// credential (see spaceCredentialQueryOptions), routed to the space's own
// resolved host.
export function spaceRecordsQueryOptions(
  space: string,
  repo: string,
  authManager: AuthManager,
  queryClient: QueryClient,
) {
  return queryOptions({
    queryKey: ["listRecords", space, repo],
    queryFn: async (): Promise<SpaceRecord[]> => {
      const cred = await queryClient.fetchQuery(
        spaceCredentialQueryOptions(space, authManager),
      );
      return listAllRecords(spaceAgent(cred), {
        space: space as SpaceRefString,
        repo: repo as DidString,
        excludeValues: true,
      });
    },
  });
}

// spaceRecordQueryOptions fetches a single record's body for the JSON viewer.
// Read via a space credential (see spaceCredentialQueryOptions), routed to the
// space's own resolved host.
export function spaceRecordQueryOptions(
  {
    space,
    repo,
    collection,
    rkey,
  }: { space: string; repo: string; collection: string; rkey: string },
  authManager: AuthManager,
  queryClient: QueryClient,
) {
  return queryOptions({
    queryKey: ["getRecord", space, repo, collection, rkey],
    queryFn: async (): Promise<{ value: unknown; cid?: string }> => {
      const cred = await queryClient.fetchQuery(
        spaceCredentialQueryOptions(space, authManager),
      );
      const response = await xrpc(
        spaceAgent(cred),
        com.atproto.space.getRecord.main,
        {
          params: {
            space: space as SpaceRefString,
            repo: repo as DidString,
            collection: collection as NsidString,
            rkey,
          },
          // Required with a space credential; the MAC it requests is not
          // checked here (see acceptRecordMacHeaders).
          headers: await acceptRecordMacHeaders(),
        },
      );
      return { value: response.body.value as unknown, cid: response.body.cid };
    },
  });
}
