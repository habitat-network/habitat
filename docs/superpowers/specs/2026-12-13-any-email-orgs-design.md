# Orgs anyone can join with a Google email

Items marked **(call)** were settled while writing this, not decided in conversation.

## Intent

Today an email can only sign in to Habitat if its domain is mapped to an org, so an org's email members must all share a domain. We want someone to create an org, invite any email on a Google account, and have that person join.

## Goals

- An experimental create page where the creator enters their email and picks how people sign in, including "Any gmail".
- Inviting by email from the existing members page, with a link the inviter sends themselves.
- Invited people sign in with Google and accept with the existing flow.

## Non-goals

- Sending email, one-time codes, or any sign-in other than Google for emails.
- Confirming the creator's email when they create the org.
- New work on revoking invites. The existing revoke stays as it is.
- Linking to the create page from app.habitat.network or the login page.
- Changing the current create-group page (`/ui/login/create-group`).

## Constraints

- **An email gets an identity in three cases only:** it is invited, it creates an org, or its domain is mapped. Looking up any other email, including at sign-in, still answers "not found" and creates nothing.
- **Pending invites are the groups spec's own:** an `org.atgrp.invite` record the group writes into the invitee's `org.atgrp.inbox` space, redeemed with `org.atgrp.requestJoin`. There is no Habitat-only invite table or token.

## Design

### Identities for emails (pear)

- `identity.EmailResolver` gets an explicit "provision this email" operation, separate from lookup. It returns the existing identity if the email has one. `ResolveEmailIdentity` keeps its behavior: existing identity, or mapped domain, or not found.
- New identities are named under the org that caused them, as domain members are today: `sam.acme.id.habitat.network`. **(call)** It needs no new reserved name. The handle stays the same if they later join other orgs.
- If the email's domain is mapped to an org, provisioning follows the existing domain path, so they also join that org at sign-in as they would today. **(call)**
- Otherwise the email row has no org. Sign-in adds people to an org automatically only when their row has one, so removing an invited member sticks.
- Every email row signs in with Google. The method no longer depends on a domain mapping.

### Creating an org

Page: `https://pear.habitat.network/ui/login/create-group-exp`, in `typescript/apps/pear-pages`. It works when opened directly, with no app sign-in in progress.

```
Create an organization                      (experimental)

Organization name   [ Acme                 ]
Handle              [ acme                 ]  acme.id.habitat.network
Description         [                      ]
Your email          [ you@gmail.com        ]  You'll be the admin.

How do people sign in?
(o) Any gmail        You invite each person.
( ) Emails at my domain    Anyone @yourcompany.com can join.

Only emails on a Google account (Gmail or Google Workspace)
can be added at this time.

[ Create organization ]
```

After creating: "Acme is ready. Sign in at app.habitat.network with you@gmail.com to connect it and invite people."

- The form posts to `network.habitat.emaildomain.createOrg`, extended with `creatorEmail`, `displayName` and `description`. `domain` becomes optional, but a request needs `creatorEmail` or `domain`. Existing `{handle, domain}` calls behave as before. **(call)**
- In one transaction: create the group, provision the creator's identity, admit them (the first member becomes admin, and their confirmation is written too), and map the domain if that option was picked.
- The domain option uses the domain of the creator's email. Public email providers (gmail.com, outlook.com, yahoo.com, icloud.com, proton.me and similar) are refused.
- Errors show on their field: handle taken or invalid, invalid email, domain taken, public domain.

**Accepted risk:** the endpoint needs no sign-in and the email isn't confirmed. Someone can make another person the admin of an org they never asked for, or claim handles and unmapped domains. They gain no access, because only that Google account can sign in. Domain and handle claiming is already possible today.

### Inviting an email

- In the app's invite dialog, the label changes from "Handle or DID" to "Handle or email". A DID still works. Typing an email skips the search suggestions, so addresses aren't sent to Bluesky's public search. **(call)**
- For an email, the app calls a new pear endpoint as the group. Pear checks that the caller could write an invite for this group (the same check as the invite write itself), provisions the identity, creates their inbox with the standard inbox policy if it's missing, and returns the DID.
- The app then continues through today's `inviteMember` with that DID, which writes the spec's invite.
- The method is added to the `network.habitat.authGroup` permission set. It is not tied to the configure or member role methods, because inviting has its own permission.
- Email invites work for any group hosted on pear, including ones made with the current form. **(call)** A group hosted elsewhere gets a clear error.
- After inviting, the dialog shows the join link with a copy button. Pending rows also get a copy-link button. Pending rows show the handle, not the email. **(call)**

### Joining

- The link is `https://app.habitat.network/join/<org DID>`. It holds no secret: only the invited identity has an invite to redeem.
- Signed out: the page asks for their email or AT Protocol handle, sends them through Google, and returns them to this page. This needs sign-in to remember where to return.
- Signed in with an invite from this org: show the org and an Accept button that calls the existing `acceptInvite`.
- Signed in without one: "No invite for <handle>. Sign in with the email that was invited."

### Connecting the new org to the app

The app can't invite for an org until an admin connects it, and that step currently sends the admin to an AT Protocol PDS even if they sign in with Google (`internal/oauthserver/oauth_server.go`, `HandleOpensocial` and the group branch of `HandleCallback`). Route it through `login.Router` so email admins go to Google. Keep the existing check that the account that signed in is the one that was named, for both kinds of account.

## Testing

- Provisioning: a new email, an email that already has an identity, two at once, and a mapped domain. Looking up an uninvited email creates nothing.
- Sign-in: an email without a domain org uses Google, a mismatched Google account is refused, and a removed invited member is not added back.
- `createOrg`: each option, public domain refused, handle or domain taken leaves nothing behind, and existing `{handle, domain}` calls unchanged.
- Invite endpoint: refused without invite permission, creates the inbox once, and the spec invite can then be redeemed.
- Connecting a group as an email admin and as a PDS admin, each refusing a different account.
- End to end: create, sign in, connect, invite an email, join through the link.

## Before release

- The Google OAuth app must be "External" and published, or outside accounts can't sign in. This is set in the Google Cloud console and isn't visible in the repo.
- Publish the updated `network.habitat.authGroup` permission set. Already connected groups may need to reconnect to get the new method; confirm during implementation.

## Delivery

One PR, in separate commits:

1. **Pear and the create page:** provisioning, sign-in, group connect, `createOrg`, and `create-group-exp`.
2. **Invites:** the endpoint, the invite dialog, and the join page.

## Known issues and follow-ups

Found in review and not fixed in this PR, most important first.

1. **A handle reveals its email.** Anyone can start a sign-in for an invitee's handle or DID and read their address: `Router.Authorize` (`internal/login/router.go`) passes it to Google as `login_hint`, which is in the redirect URL. The wrong-account error names it too. This was already true of work emails, but these are personal ones, and the app deliberately shows handles instead. Fix: send the hint, and name the email in the error, only when the person typed that email themselves.
2. **The wrong Google account ends on a JSON error.** The 401 from `failLogin` (`internal/oauthserver/oauth_server.go`) names the right email but is shown raw, with no way back, so the person has to reopen their link. Fix: an error page with a retry link.
3. **Gmail spelling variants can lock someone out.** Gmail treats `s.am@gmail.com` and `sam@gmail.com` as one account, but we compare addresses exactly, apart from case. If the invited spelling isn't the one Google reports, sign-in is refused however often they retry. Inviting both spellings creates two identities. Fix: ignore dots, and treat `googlemail.com` as `gmail.com`, when storing and comparing Gmail addresses.
4. **Misleading error for an uninvited email on the join page.** It says the email's domain isn't set up (`EMAIL_DOMAIN_NOT_FOUND_MESSAGE`, used in `typescript/apps/app/src/server/fns/auth.ts`), and the field is labelled "Work email". Fix: when `joinOrg` is set, say the email hasn't been invited and to use the one that was.
5. **The public-domain list is incomplete.** `internal/emaildomain/public.go` misses regional providers such as `yahoo.co.uk`, `hotmail.co.uk`, `outlook.fr`, `web.de`, `qq.com` and `mail.ru`. One org could claim such a domain, and anyone with a Google account on an address there would join it by signing in. Fix: add them, or use a maintained list.

Not yet tested:

- Creating, connecting, inviting and accepting with real Google accounts. The steps are in Task 7 of the [plan](../plans/2026-12-13-any-email-orgs.md); local pear needs a Google client configured.
- The invite dialog in a browser, and the Docker end-to-end suite, whose invite helper changed with the dialog.
- Two orgs inviting the same new email at once. The existing concurrency test uses one org, on SQLite only.

## Left to the builder

The new endpoint's name, how a missing org is stored on the email row, the full public-domain list, and exact wording beyond what's quoted here.
