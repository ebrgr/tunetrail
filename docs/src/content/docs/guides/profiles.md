---
title: Listening profiles
description: Share one TuneTrail instance using separate accounts and profile-specific API keys.
---

## Browse without an account

The root `/` lists profiles. Open `/<slug>` to view a person's history, charts,
statistics and currently playing track, or use the sidebar profile selector.
The URL determines the profile, so two browser tabs can show different people.
Switching profiles keeps the screen and period where possible and drops filters
that refer to the previous person's media.

Profiles start public. When the owner or an administrator protects listening
history, only they can read it. The directory still shows the profile name,
URL, avatar and protection indicator.

## Manage profiles

Every signed-in user manages their own account and profile in one place,
**My account** (`/account`), with the tabs **Account** (username, name, listen
protection, password, avatar and session), **API keys**, **History** (import
and export), **Relay**, **ListenBrainz reconciliation** and **Home page**. The address never carries an ID: the
target is always the signed-in user's own profile. The old addresses of your
own profile, `/admin?profile=<id>` and `/account/profile`, redirect to `/account`.

The **username** is also the profile address: `maria` signs in and
opens `/maria`, and changing one changes the other. It takes 1 to 64
lowercase letters without accents, numbers and single hyphens, and cannot be a
reserved word such as `admin`, `login` or `account`. A refused value is shown
with the rule and, when possible, a converted suggestion (`Maria Silva`
becomes `maria-silva`). The **name** is how TuneTrail shows the person and
accepts any text. An older account whose sign-in name differs from its address
keeps both until its first save, and the form says so beforehand.

Administrators also have **Administration** (`/admin?section=profiles`), a list of
accounts and profiles with the form to create a new one. Opening another account
there shows the same tabs under a banner naming that person and
saying you are operating as administrator; its Account tab also holds the root tools
(recovery token, administrator role, deletion review). Forms bind their
destination to the profile ID and slug, independently of other open tabs.

Create or edit a name, username and optional photo or fallback icon. Changing
the username keeps the profile's ID, history, keys, open sessions and forwarding
configuration; the previous URL returns 404 and the previous username no longer
signs in. Photos accept JPEG, PNG and static WebP; animated images and
other formats are not supported. The complete upload, including multipart data,
is limited to 5 MiB.

The avatar also has a **Background color**, chosen from a fixed list of twelve
colors (black, graphite, red, orange, amber, green, teal, blue, violet, pink,
light gray and white). The initials and the icon switch between light and dark
by themselves so they stay readable (at least 4.5:1 contrast) on every color, and
a photo covers the background. **Theme default** keeps the colors of the active
theme, and **Use initials** clears the photo and icon but keeps the background.
The color is saved with the profile in the database, not in `conf.toml`. Use the avatar form in **My account** or the selected account in `/admin` to change or clear this color.

Each profile starts with an API key. Create additional labelled keys for players,
copy them into the appropriate player's settings, or revoke them to stop future
submissions. Keys cannot be transferred between people. A player's key selects
its profile; it does not authorize profile management or other administration.
See [Setting up the Scrobbler](/guides/scrobbler).

The owner or an administrator can import or export history and configure relay.
The **Health** page shows recent submissions, relay failures and deduplication
decisions. See [Listening history ingestion](/guides/active-ingestion#ingestion-health).

To create an account for someone else, follow [Adding users](/guides/adding-users/).
For account recovery, deletion and SQLite upgrades, see
[Multiuser operations](/guides/multiuser-operations).

## Choose your Home page sections

**My account → Home page** (`/account/home`) lists the sections of your profile's
Home page that can be hidden: **Quick Facts**, **Listening hours**, **Listening
fingerprint**, **Genres, decades and countries**, **Reported software** and
**Worth rediscovering**. Everything is shown until you uncheck it and save. The
choice belongs to the profile: you and every visitor see the same Home page, and
only the owner can change it, not an administrator acting on your account.

Hiding a section tidies the Home page; it does not restrict access. The same data
stays available elsewhere, such as Rewind, the genre, decade and country
rankings and the read APIs. To restrict who can read your history, require login
on the profile. The choice is not part of the history export.

## Track rankings

Open **Top Tracks** in a profile to see plays grouped **By recording**. Select
**By release** to see how many times the profile played each recording on each
release. Plays without a known release appear under **Unknown release**.
With the same filters, the two views add up to the same play total.

The release view can be bookmarked with `?group_by=release`. Tracks with
unconfirmed recording identities stay separate, even if their titles match.
A recording is new to a profile in the period when that profile first heard
any of its occurrences.

## Changes in position

With a day, week, month or year selected, or a calendar month, ISO week or year
from the filters, the artist, album and track rankings and the Home track list
show how each item moved: **Up**, **Down**, **Same** or **New**. **New** means
the profile did not play it in the previous period, even if it played it before.
A calendar period still in progress is compared with the same stage of the
previous one. Nothing is shown for all time, or when the previous period has no
plays.

## API compatibility

Players continue to submit to `/apis/listenbrainz/1/submit-listens` with
`Authorization: Token YOUR_KEY`. The server resolves the destination from the
key rather than from a profile supplied in the payload.

History, playing-now, rankings and activity use the [ListenBrainz equivalents](/reference/dashboard-api/#legacy-route-equivalents). Scoped stats remain at `/apis/tunetrail/v1/profiles/<slug>/stats`. Summary, search, first-activity and catalog/interest/aliases/child-artists JSON reads return 404; use the browser rewind, search and entity pages, administration edit forms, and ListenBrainz `payload.oldest_listen_ts` for the first dated listen. Config, profile discovery, health and export remain at `/apis/tunetrail/v1`. Relay viewing, saving, removal and testing use the account/admin forms; PUT/DELETE relay permissions and POST relay resume remain as administrator-only JSON operations. All old `/apis/web/` addresses return 404 without redirects. Browser pages are unchanged.

Management requires a signed-in owner or administrator, depending on the
action. The legacy JSON login, logout, account, profile management, API-key, avatar, import and listen editing routes now return 404. Sign in at `/login` or `/admin` and use the protected administration forms instead. Export and the three administrative relay operations remain available.

Profile selection and personal search also work without JavaScript. Changing
the theme requires JavaScript.

## Administration forms

Forms work without JavaScript. Copy buttons and image drag-and-drop are optional
enhancements; a file input and manual key selection remain available. A submitted
form cannot be reused: refresh the page after a conflict or after restarting the
server. Sessions expire after 24 hours or 30 days with Remember me. Changing the
password asks for the current one and revokes all sessions; changing the username
also changes the profile address and keeps the sessions open.

The HTML login endpoint keeps the global limit of ten attempts
per minute. Administrative pages and downloads are marked `no-store`.

## Understand and customize Home

Home opens on **Week**. Day, Week, Month and Year are rolling windows; All covers
the dated history. The displayed range and timezone apply to the period rankings,
quick facts, listening hours and report. Activity and **All time stats** keep their
historical scope. Home shows activity, historical stats and the three rankings
before quick facts and the listening patterns.

Quick-fact charts retain their interval colors. In All, segment widths show each
interval's share of the total in one continuous bar; other periods use columns.
The strongest interval uses the highlight color. Mouse and keyboard focus show
short values, and the exact interval totals remain in the accessible table.
All has no previous-period comparison. Track ranking arrows compare shared
positions; artist and album cover cards
retain their original format without position comparisons. A new track has no
previous position, and an empty baseline has no percentage change.

**Listening fingerprint** overlays this profile's five measures with the arithmetic
mean of each available measure across all profiles. Each profile has equal weight,
regardless of play count. This aggregate includes protected profiles and profiles
that hide their radar. Empty profiles do not contribute; missing artist credits
are unavailable rather than zero. An incomplete series is identified in the
legend and is not drawn as a polygon. The original snapshot note and **Values and
definitions** table describe your profile; the dotted reference only adds a polygon
and a two-line legend.
If any profile read fails, the reference is
unavailable. This aggregate does not unlock protected pages or display individual
profiles' measures. The Rewind page does not show this section.

The facts title follows the chosen window. Night listens run from **18:00
inclusive to 06:00 exclusive** in the selected timezone. Weeks with listens count
ISO weeks touched by dated listens; the period streak counts consecutive civil
dates inside the window. All omits facts already present in historical stats.

In **My account → Home page**, choose which sections your profile shows to you
and every visitor. **Period comparison** also controls previous values and ranking
movements. **Period facts** has its own box; **Listening fingerprint** uses the existing radar preference. New sections
start visible. A section inapplicable to the current period disappears without
changing its saved preference. Hidden sections omit their exclusive data reads.
The report and its expandable values work without JavaScript.

All Home block titles use the same inset and space above their content. The
fingerprint axes and software segments show short values on mouse hover or keyboard
focus, using the same tooltips as the rest of the interface. The period facts keep night listens, active weeks, the period streak and artists
heard for the first time where applicable. The new-artist fact is omitted in All.
Large quick-fact and period-fact values use the theme’s primary color.

## History achievements

The Home shows the two most recently earned family badges beside the all-time
statistics, with **+N groups** linking to `/<slug>/milestones` when more families
have been earned. Each family contributes its highest earned level. This is a
presentation limit, not a catalog rule. **View achievements**, also available under
**More**, opens the collection of 35 levels in seven groups: plays, distinct
tracks, artists, albums, registered time, days with music and longest streak.
Icons, group colors and written criteria work without tooltips or JavaScript.

The page lists every earned level and certification, newest first, with localized
earn dates. Track certifications require 250/500/1,000 plays for Gold/Platinum/Diamond;
albums require 500/750/1,500 plays. Track counts group occurrences of the same
recording, as the default track ranking does. Certifications link to the entity
while it remains in this profile's history; awards survive removal of that history.

The criteria below the earned collection describe current all-time statistics,
regardless of the Home period. Imports can reach several levels at once. Earned
awards and their original dates remain stored even after deletions or corrections.
Dates come from the threshold-crossing listen; undated crossings use the earliest
reliably dated listen, or the profile creation date if none exists (limited to the
evaluation time). Days and streaks require reliable civil dates in the displayed
timezone. Registered time can use estimated catalog durations and does not prove
uninterrupted listening. Changing timezone may earn additional calendar awards;
it does not change a previously stored date. The first visit reconstructs dates
from available history, and subsequent appends are evaluated lazily.

Under **My account → Home page**, the owner can hide the strip for every visitor.
The details page stays available. Protected profiles apply the same access policy
to both pages. Schema version 8 adds only `profile_achievements` and
`profile_certifications`; full database backups preserve these permanent records.
