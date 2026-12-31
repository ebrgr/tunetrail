---
title: Importing data
description: How to import your existing listening history from other services into TuneTrail.
---

TuneTrail currently supports the following sources to import data from:

- TuneTrail JSON archives and Koito JSON exports
- Spotify
- Maloja
- LastFM (using https://lastfm.ghan.nl/export/)
- ListenBrainz

## How long an import takes

An import has two stages:

1. **Listens enter the history.** TuneTrail saves the listens in the file and
   then adds them to the history in the background, using only the file and its own
   catalog. TuneTrail archives are added directly while the file is read. This
   stage does not contact MusicBrainz or download images. There is no fixed limit
   of listens per second: the time depends on the size of the file and on the
   machine.
2. **Metadata arrives afterwards.** TuneTrail asks the enabled
   [metadata sources](/reference/configuration/#metadata-enrichment-sources),
   such as MusicBrainz, for missing IDs, genres and dates. The official MusicBrainz
   server accepts one request per second, so a large history can take hours. You
   can use TuneTrail in the meantime, and the work resumes after a restart. The
   Health center shows its progress.

Disabling MusicBrainz does not make the listens appear sooner; it only leaves out
the metadata that MusicBrainz provides. If you run
[your own MusicBrainz mirror](https://musicbrainz.org/doc/MusicBrainz_Server/Setup),
its [address](/reference/configuration/#tunetrail_musicbrainz_url) and a higher
[rate limit](/reference/configuration/#tunetrail_musicbrainz_rate_limit) can speed
up the second stage. MusicBrainz enrichment also has its own limit of 60 requests
per minute by default, `musicbrainz_per_minute`, which has to be raised too.

Missing images are looked up separately, at startup or when you open the page of an
artist or album.

## Choose the destination profile

Open **My account → History**. An administrator importing for someone else opens
that account under **Administration → Accounts and profiles**. Choose the import
format, upload the file, confirm that it belongs to that person and import.
ListenBrainz uses a ZIP; the other formats, TuneTrail included, use JSON. The
screen accepts up to 100 MiB per upload. For a larger file, use the import
folder described below. Export history from the same tab.

For automatic startup imports, place files under
`<config-directory>/import/<profile-id>/`, not directly under `import/`.
Startup imports run only when `TUNETRAIL_SKIP_IMPORT` is not enabled.
The selected directory determines ownership; names inside the file do not change
it. See [Listening profiles](/guides/profiles). Keep a database backup; a failed
import can have saved some records, so check before retrying.

## Upload limits and results

TuneTrail
archives stream in one listen at a time, up to 512 MiB and 1,048,576 listens,
with size and depth limits on every listen that keep malformed or hostile files
out. Spotify, Maloja and LastFM JSON imports also stream one item at a time, up to
512 MiB and 250,000 entries per file, with the same depth and size limits on
every item; the whole file is validated before the first row is saved. ListenBrainz ZIP imports allow
1,000 members, 256 MiB of expanded content and JSONL lines up to 1 MiB. Split ListenBrainz exports larger than that before upload.

Import runs synchronously. The result distinguishes newly inserted listens,
duplicates, ignored entries and errors. **Pending** counts listens that are saved
but not yet in the history. A failure can leave a saved prefix;
inspect the result before retrying. Closing the connection can cancel work, and
there is no persistent job or recoverable progress report. Completed input is
archived; failed HTTP uploads do not enter the startup import queue.

## TuneTrail archives

Export the selected profile and import the file using the TuneTrail format.
Version 4, the current format, preserves accepted event identities, occurrences,
recording groups, release credits and listen provenance, including listens with
no release. It also carries the profile's descriptive metadata (genres, tags,
years and dates, artist country, ISRC and BPM) with the name of each value's
source, never the address or instance of a service.
An archive with hundreds of thousands of listens imports in one pass without
holding the whole file in memory. Reimporting the same event into the same
profile skips it even after renaming or
splitting the file. Existing catalog entries can be reused and are not overwritten.
Profile owners' uploads preserve presentation under the existing catalog policy.
Assigning canonical MusicBrainz IDs requires an administrator.

TuneTrail continues to import versions 1, 2 and 3. Releases before favorites cannot read
version 4: add `?version=3` to the HTTP export endpoint for them (or `?version=2`
for releases before descriptive metadata). Use
`?version=1` for a Koito-compatible download; v1 omits release-less listens and
lacks stable event identities.

An archive holds no accounts, passwords, player keys, relay settings, server
metadata rules, profile presentation or `conf.toml`. In a new installation,
create the account, import the file and give the players new keys.

Cover addresses that carry credentials, such as Navidrome cover requests, are
left out. Files exported by earlier releases may contain them: keep those private,
or delete them and change the Navidrome password.

Images are not part of the JSON file. For an item the import creates, a cover
with a public web address is downloaded from that same address when first shown;
if the address no longer answers, the default image is shown. To carry the images
themselves, including the ones you uploaded, use the package.

### Images package

The JSON file is the only thing the administration screen exports and imports.
**Download this profile's images (.zip)**, or `images=1` on the HTTP export
endpoint, produces a separate package: the artist and album covers of the
profile's history, the version 4 history they belong to and a manifest with the
size and SHA-256 of each file. The package has no size limit.

Restoring it is only possible from a folder on the server. Neither the screen
nor the HTTP upload accepts it.

1. In the destination installation, create the account and profile.
2. Open the profile's administration page. The import card shows its folder,
   `import/<profile-id>/`.
3. Stop TuneTrail.
4. Copy the ZIP into that folder, inside the configuration directory. Keep
   `tunetrail` in the file name, as in `tunetrail_images.zip`.
5. Start TuneTrail with `TUNETRAIL_SKIP_IMPORT` off (the default).

The restore runs in the background while the server is already answering, and its
result appears only in the server log. The package alone restores listens and
covers, so in a new installation copy the ZIP directly instead of loading the JSON
file first. A package loaded after the JSON file does not duplicate listens, but if
the server restarts in between, the automatic cover search can fill covers first,
and those are kept.

- A cover that already exists in the destination is never replaced. Restoring from
  the folder also fills items that have no cover.
- In an installation already in use, listens arriving during the restore, or a
  cover search already running, can give an item a cover first; that one is kept.
- A package is checked before anything is saved: unexpected, missing, altered or
  compressed image files reject it. A listed file that is not a usable image is
  skipped.
- Exporting downloads the covers that were never shown, so a large profile can
  take a long time. A cover whose address no longer answers is left out and
  counted in the server log. A reverse proxy with a short timeout can interrupt
  the download.
- The history inside the package follows the JSON limits (512 MiB and 1,048,576
  listens), and one package lists at most 150,000 covers.
- Keep free space for more than twice the package size: the file you copy and
  the restored covers. The processed file is then kept in `import_complete`;
  delete it when you no longer need it.
- To estimate, allow up to about 0.5 MiB and 0.1 second of restore per cover on a
  desktop computer; most pictures are smaller, and slower hardware takes longer.
- The restore is finished when the log reports the restored covers.

If the restore does not finish, listens and covers already saved stay, and loading
the same package again from the import folder adds only what is missing:

- Server stopped during the restore: the file is still in the import folder.
  Start the server again.
- **Restore failed at startup** (for example a full disk or a busy database): the
  file stays in the import folder and the log shows the error. Fix the cause and
  restart. Until the package finishes or you remove it, startup does not run the
  automatic cover search. A package refused for its content does not hold the
  search; replace the file.
- Restore requested through the HTTP API by file name: after a failure the file
  is moved to `import_failed/<profile-id>/`, with a prefix added to its name. If
  the server stops during the request, it is left in `import_staging` under a name
  ending in `-manual`. In both cases stop TuneTrail, move the file back to the
  import folder with `tunetrail` in its name, and start it again. Do this before
  any other restart, which would run the cover search first.

Export reads pages in event ID order and fixes the insertion boundary with
the first page. Events added later appear in a subsequent export. Deletions
and changes to catalog metadata can still affect pages that have yet to be
read. Use a SQLite backup for a full point-in-time copy. An archive restores accepted listens in
one transaction. Pending receipts, relay queues and raw ingest logs are
part of the database backup.

### Restoring over an existing history

Restoring a version 2, 3 or 4 archive does not count a listen twice. A listen in the file
is already present, and is not saved again, when the destination profile has:

- the same event, as above; or
- a listen at the same second, with the same track title and the same artists.

This is automatic, with no option to force those listens in. The upload result
counts them under **Duplicates**. Imports from the folder or through the HTTP API
write the counts to the server log (`saved` and `already_present`).

- Matching is one to one. If the profile has one such listen and the file has
  three, two are saved. A profile without that history receives every repetition.
- The same track heard at any other time is imported.
- Titles and artist names ignore Unicode composition and repeated or surrounding
  spaces. Capitals, accents, punctuation and text such as "feat." must be equal.
  Alternative names already known in the destination count; names that another
  profile imported are never used.
- The number of artists must be the same. Different MusicBrainz recording or
  artist IDs make two different listens.
- The album is not compared when recognizing a listen.
- Two different events from the same installation are never treated as one, so a
  listen deleted and recorded again there can appear twice after a new restore.
- A recognized listen keeps its own client, played time and provenance; nothing
  from the file is merged into it, including descriptive metadata.
- A manual metadata field already filled in the destination is kept.

A listen renamed on either side, or spelled differently, can therefore still be
imported next to the existing one.

For the listens that are saved, the restore reuses the tracks, albums and artists
that the destination profile has already listened to. An administrator's restore
also reuses album tracks that nobody has listened to. A track is reused only on
the same album, and an album only when its artists agree. When two entries could
match, when the file keeps apart two items that look the same, or when
MusicBrainz IDs conflict, new entries are created instead of joining them. Reused
entries are not changed. Artists that share a name and have no MusicBrainz ID
cannot be told apart.

## Spotify

To get your data from Spotify, you first need to request your extended streaming history from [the Spotify privacy page](https://www.spotify.com/us/account/privacy/).
The export could take up to 30 days, according to Spotify. Then, all you have to do is put the `.json` files from your data export into the selected profile's `import/<profile-id>/` folder in your config directory, and restart TuneTrail. The data import will then start automatically.

TuneTrail relies on file names to find files to import. If the files aren't being imported automatically, make sure they contain `Streaming_History_Audio` in the file name.

![The Spotify data export page](../../../assets/spotify_export.png)

## Maloja

You can download your data from Maloja by clicking the `Export` button under Download Data on the `/admin_overview` page of your Maloja instance.
Then, put the resuling `.json` file into the selected profile's `import/<profile-id>/` folder in your config directory, and restart TuneTrail. The data import will then start automatically.

TuneTrail relies on file names to find files to import. If the files aren't being imported automatically, make sure they contain `maloja` in the file name.

:::note
Maloja may have missing or inconsistent track duration information, which means that the 'Hours Listened' statistic may be incorrect after a Maloja import. However, track durations will be filled in as you submit listens using the API.
:::

## LastFM

First, create an export file using [this tool from ghan.nl](https://lastfm.ghan.nl/export/) in JSON format. Then, place the resulting file into the selected profile's `import/<profile-id>/` folder in your config directory.
Once you restart TuneTrail, it will automatically detect the file as a Last FM import, and begin adding your listen activity immediately.

TuneTrail relies on file names to find files to import. If the files aren't being imported automatically, make sure they contain `recenttracks` in the file name.

:::note
LastFM exports do not include track duration information, which means that the 'Hours Listened' statistic may be incorrect after importing.
However, track durations will be filled in as you submit listens using the API.
:::

## ListenBrainz

Create a ListenBrainz export file using [the export tool on the ListenBrainz website](https://listenbrainz.org/settings/export/). Then, place the resulting `.zip` file into the `import`
folder for the destination profile (`import/<profile-id>/`) in your config directory. Once you restart TuneTrail, your ListenBrainz activity will immediately start being imported.

TuneTrail relies on file names to find files to import. If the files aren't being imported automatically, make sure they contain `listenbrainz` in the file name.

## Reconcile ListenBrainz history

Open **My account → ListenBrainz reconciliation** (after Relay). Administrators
can use the same tab while operating another account. If the token is missing,
**Fill in token** opens that profile's Relay page and saving returns here.
Saving the token turns on the relay, just as a normal relay save does.
Reconciliation accepts only the official `https://api.listenbrainz.org/1`
destination and reuses its saved token; it never asks for another credential.

**Consult ListenBrainz** explicitly requests a new official full-history export.
ListenBrainz prepares it asynchronously and may send an email. Use **Update
status** after at least 30 seconds; the same export is reused. If preparation
stalls, **Cancel this consultation**
abandons the local request and lets you consult again. It deletes nothing on
ListenBrainz. Missing exports and unusable downloads show a failure reason and
allow a new consultation. You can leave and return, including after a server restart. No request is made merely by opening
the tab. Export downloads are limited to 256 MiB compressed and expanded,
1,000 archive members, 100,000 listens and 1 MiB per JSONL line; each selected
listen snapshot must also fit the ingestion limit of 10 KiB. Oversized or
malformed exports are refused rather than partially presented as complete.

After download, already recorded listens are omitted. Browse all candidates in
pages of 50, filter by declared origin and UTC dates, or inspect ambiguous and
invalid rows separately. Origin names are reported by clients, not proof of
which application submitted a listen. The origin prefers the declared service,
then service name, media player, original submitting client and current submitting
client. Equivalent labels share a filter; "via" identifies a different current
sender. Ambiguous rows cannot be imported through this screen and no override
is offered. **Do not import**, for an item or a page selection, remembers a reversible
choice for this profile and ListenBrainz account. **Restore** makes it available
again. The exclusions list also offers **Restore all remembered choices**, including
choices whose old metadata no longer appears in the latest export. Nothing is deleted from ListenBrainz or from the local history.
Metadata changes upstream can make an excluded listen appear different; review
uncertain matches before importing.

**Import all** opens a confirmation with the destination and count. It covers
all pages and origins of the consulted export, even when the list has a filter;
remembered exclusions and ambiguous rows stay out. The review timer is renewed
whenever you view a list page, filter, confirmation or selection. A preview
expires after 30 minutes without review. If local history changes, review the
updated count before confirming.
**Import selected** and **Do not import selection** share the controls above the
list. Check the listens you want, or use **Select all on this page** to reload
this page with its checkboxes checked. That selection applies only to the current
page; pagination and filters start with unchecked boxes. Import selected opens
a confirmation with the exact count and rows. The remaining listens stay
available in the same consultation, and **Import all** remains available after
a partial import finishes.

Confirming returns immediately after recording the local job. Admission runs in
bounded background batches, independently of the browser connection; progress
refreshes automatically through ordinary HTTP documents every two seconds,
without JavaScript. A manual update link remains available. Confirmed jobs
resume automatically after a server restart, including between receipt
admission and its checkpoint. Metadata enrichment runs separately in the
background and does not block the import.

After local receipt processing, Import completed: N listens reports the
number actually imported in that operation. A received/review warning appears
only while there are pending receipts. Imported or already recorded listens are
omitted from every reconciliation list and pending count, including on a fresh
consultation. Exact-second matches compare normalized titles and complete
artist credit sets, ignoring credit order and `;`/`/` presentation differences;
a different song or a partial artist match does not count as already recorded.

**Finish import** closes the result and returns this tab to its initial state.
It deletes neither listening history nor remembered exclusions. **Read again
from ListenBrainz** requests a new server export even when the previous one is
recent; it does not reuse the completed export. The new preview still omits
history already recorded locally and applies remembered exclusions. Historical
imports are not forwarded to the relay.

Reconciliation jobs and exclusions live in the private `reconciliation/`
directory under the configuration directory. Account names are not used as
filenames and the relay token is never copied there. Keep that directory in a
full configuration-directory backup made with TuneTrail stopped, together
with the matching database, configuration and images. A SQLite-only backup or
profile JSON export does not preserve these choices. Restoring the matching
private directory restores exclusions and recovery checkpoints. Deleting a
profile removes its reconciliation files; empty coordination lock files may
remain. Treat snapshots and exclusions as private listening history, even
though they contain no token.

### Origin evidence and portability

ListenBrainz API receipts and file/reconciliation imports retain declared
`music_service`, `music_service_name` and `original_submission_client` in their
immutable receipt snapshots, alongside the existing player and sender. Service
labels are normalized only when read; the recorded client grouping is unchanged.
`origin_url` is limited to 2,048 bytes, HTTP(S) only; userinfo, query parameters
and fragments are removed. Oversized or invalid URLs are omitted.

The full SQLite backup preserves this evidence. The current TuneTrail profile JSON/package export and restoration do not preserve these raw origin fields;
they retain the existing client/catalog/provenance projection. A historical
receipt cannot gain missing fields retroactively: a richer keyed retry keeps the
original snapshot and records an immutable observation without creating a listen
or opening a conflict. Marking a reviewed receipt as a duplicate keeps its
snapshot linked to the existing event. Explicitly discarding an unresolved
receipt deletes its snapshot and observations; the discard audit keeps only
reasons and actor/time metadata. Keep the full database backup for future origin
analysis. No chart is included in reconciliation.

## Favorites in version 4

Version 4 adds an optional `favorites` array. Each item has `recording_mbid` or
`recording_msid`, `score` (1 or -1), and `created_at` (Unix seconds). Favorites
without listens are included. Restore keeps the newer timestamp when an identity
already has feedback in the destination profile. Versions 1 to 3 have no favorites;
restoring them leaves existing favorites unchanged. Optional unknown fields are
ignored, allowing later optional archive additions without another version bump.
Whole-database backups also preserve feedback.
