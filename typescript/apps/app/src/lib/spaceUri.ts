// currentSpaceUri rewrites a space URI in the spaces alpha's older
// at://{did}/space/... form to the current at:space/{did}/... form, and
// returns any other string as is. Links copied before the move to the
// stable form (#1708) still carry the old one. It's the same rewrite as
// normalizeSpaceUri in internal/spaceSync, which the browser can't import
// without the rest of the syncer.
export function currentSpaceUri(uri: string): string {
  const legacy = LEGACY_SPACE_URI.exec(uri);
  return legacy ? `at:space/${legacy[1]}/${uri.slice(legacy[0].length)}` : uri;
}

const LEGACY_SPACE_URI = /^at:\/\/([^/?#\s]+)\/space\//;
