---
title: Adding users
description: Create an account and profile for another person, hand over their API key, and activate the account with a one-time token.
---

Each person who uses your server gets an account and a listening profile. The
administrator creates both in one step, gives the person a one-time activation
token, and the person picks their own password. The names in the screenshots
(Maria Silva, `maria`) are made up.

You need to be signed in as an administrator. If you have not signed in yet, see
[First sign-in](/guides/installation/#first-sign-in).

## 1. Create the account and profile

Open the **+** button in the sidebar, then **More**, and choose **Accounts and
profiles** under Administration.

![The More menu with the Administration group open](../../../assets/adding-users/1-more-menu.png)

The page lists the existing accounts and has a form at the bottom:

- Name is how TuneTrail shows the person. It can be any text.
- Username signs the person in and also becomes the profile address, so `maria`
  gives `/maria`. Use lowercase letters without accents, numbers and hyphens.
  A few words are reserved for the server itself, such as `admin`, `login`,
  `account` and `chart`.
- Icon and Photo are optional. You can change them later.

![The create form filled in with the name Maria Silva and the username maria](../../../assets/adding-users/2-create-form.png)

Select **Create account and profile**. TuneTrail opens the new profile and
confirms with "Profile created with an initial key."

![The new profile page, with the Access box showing the activation token button](../../../assets/adding-users/3-profile-created.png)

The account is pending: it has no password yet, so nobody can sign in to it. It already appears in the directory and can receive listens through its key.

## 2. Get the API key

The profile starts with one API key. It is what a scrobbler or player sends to
prove which profile a listen belongs to. Open the **API keys** tab and expand
**Initial key** to see it.

![The API keys tab with the initial key expanded](../../../assets/adding-users/4-api-keys.png)

Use **Copy** and pass the key to the person, or paste it into their player
yourself. Where it goes depends on the player: see
[Setting up the scrobbler](/guides/scrobbler/) and
[Pano Scrobbler](/guides/pano-scrobbler/).

A few details about keys:

- Anyone who has a key can also read that profile's statistics, even when the
  profile is private. Send it the way you would send a password.
- You can create more keys with a label each, for example one per device, and
  revoke a single key without touching the others.
- The person can see and manage their own keys later in My account → API keys.

## 3. Issue the activation token

Go back to the **Account** tab. In the **Access** box, select **Issue activation
token (24 hours)**.

TuneTrail shows the token once.

![The page showing the one-time activation token](../../../assets/adding-users/5-activation-token.png)

Copy it now and send it to the person together with their username. The token is
single use and expires after 24 hours. If it runs out before they use it, or you
lose it, issue a new one from the same button, which replaces the old one.

## 4. The person activates the account

The person opens `/admin/redeem` on your server and fills in four fields:

- Username: `maria`
- Account token: the token you sent
- New password: at least 8 characters and at most 72 bytes. Accents and emoji
  use more than one byte. There are no other rules, so a long phrase or a
  password manager works well.
- Confirm password

![The redeem form with the username, token and password filled in](../../../assets/adding-users/6-redeem.png)

:::note
If the browser is already signed in as an administrator, sign out first. The
form says so at the top of the page.
:::

After **Redeem account token**, TuneTrail sends the person to the sign-in page with
the message "Password set. Sign in with your username and the new password."

![The sign-in page after redeeming, with the Password set message](../../../assets/adding-users/7-after-redeem.png)

## 5. Check that it works

The person signs in at `/login`. My account opens with their name, their
profile address and the same tabs you saw: Account, API keys, History, Relay,
ListenBrainz reconciliation and Home page.

![The My account page of the new user, signed in as maria](../../../assets/adding-users/8-signed-in.png)

The profile is now active. Listens sent with the API key from step 2 show up
at `/maria`.

## If someone forgets their password

Open the person's account from **Accounts and profiles** and issue a token the
same way. A recovery token works for 30 minutes, and redeeming it sets a new
password and ends the person's other sessions. For the full list of account
operations, see [Listening profiles](/guides/profiles/) and
[Multiuser operations](/guides/multiuser-operations/).
