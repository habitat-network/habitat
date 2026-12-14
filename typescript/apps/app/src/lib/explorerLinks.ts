import { linkOptions } from "@tanstack/react-router";
import type { ExplorerPath } from "./explorerUri";

// explorerLink is the explorer route for path in org's explorer: one route
// per segment of the space URI path names, from the group's space types
// down to one record.
export function explorerLink(org: string, path: ExplorerPath) {
  const { spaceType, skey, repo, collection, rkey } = path;
  if (spaceType === undefined) {
    return linkOptions({ to: "/g/$org/explorer", params: { org } });
  }
  if (skey === undefined) {
    return linkOptions({
      to: "/g/$org/explorer/$spaceType",
      params: { org, spaceType },
    });
  }
  if (repo === undefined) {
    return linkOptions({
      to: "/g/$org/explorer/$spaceType/$skey",
      params: { org, spaceType, skey },
    });
  }
  if (collection === undefined) {
    return linkOptions({
      to: "/g/$org/explorer/$spaceType/$skey/$repo",
      params: { org, spaceType, skey, repo },
    });
  }
  if (rkey === undefined) {
    return linkOptions({
      to: "/g/$org/explorer/$spaceType/$skey/$repo/$collection",
      params: { org, spaceType, skey, repo, collection },
    });
  }
  return linkOptions({
    to: "/g/$org/explorer/$spaceType/$skey/$repo/$collection/$rkey",
    params: { org, spaceType, skey, repo, collection, rkey },
  });
}
