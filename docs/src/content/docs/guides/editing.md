---
title: Editing data
description: How to edit artist, album, and track information in your TuneTrail instance.
---

Catalog metadata, images and merges are shared by every profile, so editing them
requires an administrator session. A player API key cannot edit anything.
History changes belong to the selected profile.

Sign in at `/login`, then open the artist, album or track you want to change.
The media actions on that page are **Add listen**, **Edit item**,
**Replace image**, **Merge items** and **Delete item**. The **Edit metadata**
link in the **Music metadata** section is a separate task for genres, tags and
dates.

#### Editing

**Edit item** manages aliases, artists and the MusicBrainz ID. You can add and
remove aliases, and mark one as primary to use it as the display name. TuneTrail
also uses aliases to match incoming plays and to search, which helps with music
written in a script you don't type.

A MusicBrainz ID must be unique among items of the same type (artists, albums or
tracks).

#### Editing images

**Replace image** accepts a file or an image URL. An administrator can also drag
an image file onto the cover of an artist or album page. A track shows the image
of its album.

#### Missing images

Administrators have an **Images** tab under **Health** (`/admin/health?tab=images`)
that lists the artists and albums without an image, or whose image cannot be
shown, with the reason:

- **No image**: none was recorded.
- **The image file is not on this server**: the file was lost, or an import
  recorded the image without downloading it. It is downloaded when the item is
  opened, if its address still works.
- **The image address no longer works**: the file is not on this server and, at the
  last attempt, the address answered that the image does not exist (HTTP 404 or 410).
  A timeout, a network failure or a server error does not count.

Opening the list contacts no image address. The catalog is shared, so the list is
the same for every profile. **Search image** first tries the address of an image
that is not on this server, then asks the configured sources, and reports the
result; **Upload image** opens the item's artwork task. A lost uploaded image can
only be uploaded again.

The artwork task of an artist or album also offers **Search for the image again**.
It replaces the current image, including one chosen by URL, only when a source
returns another one and the file downloads, or when the current file is not on
this server. Uploaded images and images of unknown origin are never searched
again or replaced. The same source tends to return the same image, so upload the
right one when a cover stays wrong.

#### Merging items

Open **Merge** on a track and choose the occurrence you want to reconcile.
Search also finds tracks without an album, labeled **Unknown release**
(**Lançamento desconhecido** in Portuguese). Select a destination yourself; no
automatic merge is suggested. You can merge in either direction. When both
recordings have a MusicBrainz ID, the result offers a review that clears the
standalone track's ID first and preserves the album recording's ID, including
when the standalone track is the destination. If that track shares a recording,
only that occurrence leaves it before merging. Undo restores the recording
association, but does not restore the cleared ID.

The review shows the affected profiles. Merging tracks joins only their
recording identity. Both the source and destination tracks keep their releases,
metadata and listens, including multiple events in the same second. A known
MusicBrainz recording ID takes precedence over a provisional identity. Tracks
with conflicting recording IDs require separate review.

##### Undoing a track merge

An administrator can undo a track merge for 30 days. Open **Merge** on either of
the two tracks, usually the destination you land on after merging. **Merges you
can undo** lists each one with both tracks, the deadline and an **Undo merge**
button. There is nothing to type, and the button also works without JavaScript.

If a later merge moved the same occurrences, the undo is refused and nothing
changes; undo the later merge first. Separating a track removes it from the undo
history, so no undo moves it back; the other tracks of that merge can still be
undone. Merging the same two tracks again replaces their earlier entry, so other tracks
that had moved with that earlier merge can no longer be undone. An
expired or already undone merge is no longer listed, and a page that was left
open says so. Other metadata edits
preserve the undo window. Deleting an occurrence removes its entry from the undo
history. Later track merge and undo operations prune expired entries. The legacy JSON merge and undo endpoints have been removed; use these administration tasks instead.

Artist and album merges move catalog associations into the destination and cannot
be undone. The destination artist keeps its primary name and adds the source
artist's names as secondary aliases. TuneTrail can match new listens sent under
the old name when it identifies a single artist. If the source artist's primary
name came from a profile import, the merge makes it available for matching across
profiles as a secondary alias. Imported aliases that were already secondary on
the source artist keep their original profile scope.

#### Recording ID of a track without an album

A track without an album keeps its MusicBrainz ID in its recording. Its **Edit**
page shows a **Recording** section with the ID and whether a source declared it
or a release confirmed it.

- If no other track shares the recording, enter a corrected ID and save it.
  Leave the field blank to clear the ID. The change applies to all profiles
  and asks the metadata sources again. A corrected ID is used for every later
  lookup; after clearing, listens that arrived with the old ID can still use it
  as a lookup hint, so prefer entering the right ID when you know it.
- If the ID already belongs to another recording, the page offers to review a
  merge into it. The merge clears this track's ID first and can be undone for
  30 days, as described above.
- If other tracks share the recording, which happens when different tracks
  declared the same ID, use **Review separating this track**. The review lists
  the listens of every profile. Separating keeps every listen, gives the track
  its own recording without ID, revises its receipts with `recording_reconciled`
  and asks the metadata sources again. Rankings count it apart from then on.

Tracks with an album keep their MusicBrainz ID in the metadata form above.

When a release later confirms a declared ID, only tracks whose own received
listens declared that ID and that show a different title or artists leave the
recording. Tracks from history without receipts, such as listens brought over
from a Koito v2 database, and tracks joined by a merge stay and are confirmed
together with it. Use **Review separating this track** for those if needed.

#### Spellings that differ only by letter case

A new listen whose artist, album or track title differs from an existing entry
only by letter case (for example `FAIXA` and `Faixa`, or `ATÉ` and `Até`) joins
that entry automatically. Accents, punctuation and spaces still count, so `Ate`
and `Até` stay apart. This happens only when exactly one existing entry matches
and no MusicBrainz ID contradicts it; with several matching entries the listen
goes to identity review when review is on, and otherwise creates a new entry as
before. The catalog keeps the spelling it saw first; the spelling that arrived
stays in the receipt, where the health inbox shows the reason
`case_fold_match` and the rule `casefold-v1`. Listens recorded before this rule
are not joined.

There is no undo for one listen. Correct a wrong association with the existing
tools: artists and albums can only be corrected by merging, because they have
no manual separation; for a track without an album, use the recording ID tools
above (**Review separating this track**), which change the track's recording but
do not move individual listens.

#### Deleting items

Use **Delete** and review the affected items and listens before confirming. Deleting a track occurrence removes its listens and keeps the other occurrences of the same recording. For a single listen, open the history in the relevant profile and select the event you want to remove.

:::danger

Deleting items is irreversible.

:::

## The management page

**Manage this item** opens `/<slug>/manage/<kind>/<id>`.
The administrator edits shared catalog metadata; the profile is the navigation
context. Search for an existing artist or merge destination, edit aliases/MBID,
mark an album as a compilation, or upload artwork. Clearing the MBID input keeps
the current value; it does not remove an existing MBID. Track artwork always
targets the track's real album.

Artwork accepts JPEG, PNG and static WebP. Animated images and other formats are
not supported. Artwork is limited to 10 MiB, 10,000 pixels per dimension and
40 million pixels.
HTTP(S) downloads use a ten-second timeout and up to three validated redirects.
Shared old artwork remains available until orphan collection.

Manual listens use an IANA timezone. Nonexistent daylight-saving times are
rejected; ambiguous times require an explicit UTC offset. Offsets with historical
seconds are not supported. The history's **Manage** link selects the exact listen
for confirmation and returns to the filtered history after deletion.

Deletion and merging require a separate global impact review and final POST.
The review names the source, destination and surviving ID. The current item
starts as the source; use Reverse direction to change that choice
and always read the review.
A changed catalog/history requires a fresh review. Artist merges keep the
destination's primary name and add the source aliases as secondary aliases.
Album merges keep the destination metadata and remove the source aliases.
Artist and album merges are permanent.
Track merges preserve both occurrences, their metadata and every listen, apart
from an explicitly reviewed recording ID cleanup. They can be undone for 30 days
from the track's **Merge** task, as described above.

## Album participation after track edits

Album artists include independent album credits and artists credited on any of
its tracks. Adding or removing a track artist updates that participation
immediately. Another track can still justify the same artist's participation.
Selecting a participating artist as the album's primary artist creates an
independent album credit that survives later track edits.

Existing album credits are preserved:
older versions did not record whether a credit belonged to the album or came
from a track. Consequently, an old mistaken association can remain visible after
editing a track. There is no automatic cleanup of these ambiguous credits.

### Reviewing an old mistaken association

Album metadata is shared by all profiles. Review the artist and album together,
including their other tracks and album credits, before deciding that an old
association is wrong. Do not delete the artist, album or track to remove a credit.

For an administrator familiar with SQLite, the following is an offline,
single-association repair. Stop every application instance, back up the
complete data directory (including SQLite sidecars), and first rehearse on a
copy. Open the database with `sqlite3 tunetrail.db`, enable foreign keys and
replace the example IDs with the pair you reviewed. This is not a bulk cleanup.

```sql
.bail on
.parameter init
.parameter set @artist 123
.parameter set @album 456
PRAGMA foreign_keys=ON;
BEGIN IMMEDIATE;
SELECT ar.artist_id, ar.release_id, ar.is_primary, aa.alias, ra.alias
FROM artist_releases ar
LEFT JOIN artist_aliases aa ON aa.artist_id=ar.artist_id AND aa.is_primary=1
LEFT JOIN release_aliases ra ON ra.release_id=ar.release_id AND ra.is_primary=1
WHERE ar.artist_id=@artist AND ar.release_id=@album;
DELETE FROM artist_releases
WHERE artist_id=@artist AND release_id=@album AND is_primary=0
  AND NOT EXISTS (
    SELECT 1 FROM artist_tracks a JOIN tracks t ON t.id=a.track_id
    WHERE a.artist_id=@artist AND t.release_id=@album
  )
  AND EXISTS (
    SELECT 1 FROM artist_releases other
    WHERE other.release_id=@album AND other.artist_id<>@artist
  );
SELECT changes();
PRAGMA foreign_key_check;
PRAGMA integrity_check;
```

Before committing, confirm exactly one association changed, the foreign-key
check has no rows, and the integrity check returns `ok`. Otherwise enter
`ROLLBACK;`. Enter `COMMIT;` only after these checks. The guards refuse primary
credits, credits supported by another track, and the last stored album credit;
removing that last credit would activate the existing album-deletion trigger.
A refused repair needs further review, not removal of the guards.

Restart and verify the artist page in the affected profiles. To undo a committed
repair, stop the application and restore the complete backup. Restoring an older
backup also removes changes recorded since that backup; export newer listens
before restoring if necessary. There is no database migration or downgrade in
this procedure.
