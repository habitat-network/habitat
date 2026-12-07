import { test, expect } from "../harness/fixtures";
import { pdsDelegationToken } from "../harness/pds";
import {
  AppControl,
  EventStream,
  jetstreamSpacesStatus,
  type SpaceEvent,
} from "../harness/jetstreamSpaces";

const syncAddress = process.env.E2E_JETSTREAM_SPACES_ADDRESS;
const pdsAddress = process.env.E2E_PDS_ADDRESS;

test.skip(
  !process.env.E2E_APP || !syncAddress || !pdsAddress,
  "needs the compose test bed (serves the app, the PDS and jetstream-spaces)",
);

// jetstream-spaces, the upstream space sync service, follows a group space
// pear hosts. The test plays the app that runs it: it lists the space in its
// catalogue and lends the daemon a delegation from the group's creator, whose
// PDS issues it. The daemon then exchanges that at pear (authorizeSpaceSync)
// for a space credential, registers for pear's notifications, lists the
// space's writers, and reads each writer's repo from wherever it is hosted:
// the group's own from pear, the creator's from the PDS.
test("jetstream-spaces syncs a group's members space from pear", async ({
  page,
  chalk,
  pdsAccounts,
}) => {
  // A group's sign-up, then the daemon's catalogue, credential and import
  // rounds, each of which polls.
  test.setTimeout(120_000);
  const ivy = pdsAccounts.ivy;
  let control: AppControl | undefined;
  let events: EventStream | undefined;
  try {
    await test.step("create a group", async () => {
      await chalk.signIn(ivy);
      await chalk.createGroup("E2E Sync", ivy);
    });
    const group = chalk.groupDid();
    const space = `at:space/${group}/org.atgrp.members/self`;
    const inSpace = (did: string, collection: string) => (e: SpaceEvent) =>
      e.$type === "network.bsky.jetstream.subscribeEvents#commit" &&
      e.space === space &&
      e.did === did &&
      e.collection === collection;

    control = await AppControl.connect({
      address: syncAddress!,
      authorize: async (s) => ({
        delegationToken: await pdsDelegationToken(pdsAddress!, ivy, s),
        grantId: `ivy-${ivy.did}`,
      }),
    });
    events = await EventStream.open(syncAddress!, {
      spaceTypes: ["org.atgrp.members"],
    });

    await test.step("the daemon imports the space's records", async () => {
      await control!.manage(space);
      // The group's own records live at pear: its roles and the creator's
      // membership.
      await events!.waitFor(inSpace(group, "org.atgrp.role"));
      await events!.waitFor(inSpace(group, "org.atgrp.membership"));
      // The creator's confirmation lives in her own repo, on her PDS.
      await events!.waitFor(inSpace(ivy.did, "org.atgrp.confirmation"));
    });

    await test.step("a later write reaches the stream", async () => {
      // A new role is a record the group writes at pear; pear tells the
      // daemon (notifySpaceUpdate, at the endpoint it registered), which
      // reads the change from pear.
      await chalk.openGroup(group, "roles");
      await page.getByRole("button", { name: "New role" }).click();
      const dialog = page.getByRole("dialog", { name: "New role" });
      await dialog.getByLabel("Name").fill("Reviewer");
      await dialog.getByRole("button", { name: "Save", exact: true }).click();
      await expect(dialog).toBeHidden();
      await chalk.expectClean();
      const role = await events!.waitFor(
        (e) => inSpace(group, "org.atgrp.role")(e) && e.rkey === "reviewer",
      );
      expect(role.record).toMatchObject({ displayName: "Reviewer" });
    });

    await test.step("withdrawing the space removes it from the stream", async () => {
      control!.withdraw(space);
      // A repoRemoved for each author the daemon imported.
      for (const author of [group, ivy.did])
        await events!.waitFor(
          (e) =>
            e.$type === "network.bsky.jetstream.subscribeEvents#scope" &&
            e.space === space &&
            e.did === author &&
            JSON.stringify(e).includes("catalogueWithdrawn"),
        );
    });
  } catch (err) {
    await test.info().attach("jetstream-spaces", {
      body: JSON.stringify(
        {
          status: await jetstreamSpacesStatus(syncAddress!).catch(String),
          controlRequests: control?.requests,
          events: events?.events,
        },
        null,
        2,
      ),
      contentType: "application/json",
    });
    throw err;
  } finally {
    control?.close();
    events?.close();
  }
});
