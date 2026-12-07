import siteStorage from "@generated/site-storage";

// Concept pages share one Build / Protocol tab choice (groupId "audience").
// Docusaurus selects a tab from `?audience=` but only remembers a choice the
// reader clicks. Remember the one a link carried too, so a reader sent in
// from the landing page keeps their view on the next concept page.
const VALUES = new Set(["build", "protocol"]);

// The key the Tabs component reads for groupId "audience": its base key plus
// the site's storage namespace.
const KEY = `docusaurus.tab.audience${siteStorage.namespace}`;

export function onRouteDidUpdate({ location }) {
  const audience = new URLSearchParams(location.search).get("audience");
  if (!VALUES.has(audience)) return;
  try {
    window[siteStorage.type].setItem(KEY, audience);
  } catch {
    // Storage unavailable (private mode): the query string still works.
  }
}
