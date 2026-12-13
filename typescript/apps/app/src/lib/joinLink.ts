// joinLink is the page where someone invited to org accepts, which whoever
// invited them sends them. It holds no secret: only an invited account can
// join through it.
export const joinLink = (origin: string, org: string) =>
  `${origin}/join/${org}`;
