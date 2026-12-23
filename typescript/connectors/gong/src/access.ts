// Who may see whose calls, from Gong's permission profiles and reporting lines. Gong never says who
// can see a call, so everything the connector shows anyone rests on these rules.

export type Kind = "calls" | "coaching" | "insights";

export interface Access {
  level: string;
  teamLeadIds: string[];
}

export interface Person {
  id: string;
  email?: string;
  /** First and last, for the page that links users to members. */
  name?: string;
  active: boolean;
  managerId?: string;
}

export interface Profile {
  id: string;
  workspace: string;
  userIds: string[];
  access: Record<Kind, Access>;
}

export interface People {
  persons: Person[];
  profiles: Profile[];
  workspaces: string[];
}

export class Rules {
  private persons: Map<string, Person>;
  /** workspace → user → every profile that lists them there. */
  private profiles = new Map<string, Map<string, Profile[]>>();
  private above = new Map<string, Set<string>>();

  constructor(people: People) {
    this.persons = new Map(people.persons.map((person) => [person.id, person]));
    for (const profile of people.profiles) {
      let users = this.profiles.get(profile.workspace);
      if (!users) this.profiles.set(profile.workspace, (users = new Map()));
      for (const user of profile.userIds) {
        const listed = users.get(user);
        if (listed) listed.push(profile);
        else users.set(user, [profile]);
      }
    }
    for (const person of people.persons) {
      // A set keeps the order it was filled in, so it is also the nearest-first list.
      const above = new Set<string>();
      let next = person.managerId;
      while (next && next !== person.id && !above.has(next)) {
        above.add(next);
        next = this.persons.get(next)?.managerId;
      }
      this.above.set(person.id, above);
    }
  }

  /** subject null: nobody in particular, so only level "all" covers it. */
  covers(viewer: string, subject: string | null, workspace: string, kind: Kind): boolean {
    const person = this.persons.get(viewer);
    const profiles = this.profiles.get(workspace)?.get(viewer);
    if (!person?.active || !profiles) return false;
    // Seen in two profiles (moved while they were being read): only what both allow.
    return profiles.every((profile) => this.allows(person, profile.access[kind], subject));
  }

  /** Every active user who covers subject, sorted. */
  viewers(subject: string | null, workspace: string, kind: Kind): string[] {
    const users = [...(this.profiles.get(workspace)?.keys() ?? [])];
    return users.filter((user) => this.covers(user, subject, workspace, kind)).sort();
  }

  /** Active, and every profile there gives some calls access. */
  readsOwn(user: string, workspace: string): boolean {
    // Every level that gives any access covers the viewer's own calls.
    return this.covers(user, user, workspace, "calls");
  }

  isActive(user: string): boolean {
    return this.persons.get(user)?.active ?? false;
  }

  /** Active users with any profile in the workspace, or in any workspace for null, sorted. */
  withProfile(workspace: string | null): string[] {
    const listed =
      workspace === null ? [...this.profiles.values()] : [this.profiles.get(workspace)];
    const users = new Set(listed.flatMap((profiles) => [...(profiles?.keys() ?? [])]));
    return [...users].filter((user) => this.isActive(user)).sort();
  }

  /** Every manager above the user, nearest first; a cycle ends the walk. */
  managersAbove(user: string): string[] {
    return [...(this.above.get(user) ?? [])];
  }

  /**
   * The workspaces where any profile lists the user, one of level "none" included. Empty for a user
   * in no profile: nothing is known about them, so never read that as "covered everywhere".
   */
  workspacesOf(user: string): string[] {
    const workspaces = [...this.profiles].filter(([, users]) => users.has(user));
    return workspaces.map(([workspace]) => workspace).sort();
  }

  /** What one profile's setting lets the viewer see. A level not named here gives nothing. */
  private allows(viewer: Person, access: Access, subject: string | null): boolean {
    const { id, managerId } = viewer;
    const under = (manager: string) =>
      subject !== null && (this.above.get(subject)?.has(manager) ?? false);
    let byLevel: boolean;
    switch (access.level) {
      case "all":
        return true;
      case "managers-team":
        // Recorded as their own manager, they have none: their "team" would be their reports.
        byLevel = subject === id || (!!managerId && managerId !== id && under(managerId));
        break;
      case "report-to-them":
        byLevel = subject === id || under(id);
        break;
      case "own":
      // The CRM accounts a user can open are not in Gong's API.
      case "account":
        byLevel = subject === id;
        break;
      default:
        return false;
    }
    return byLevel || access.teamLeadIds.some((lead) => subject === lead || under(lead));
  }
}
