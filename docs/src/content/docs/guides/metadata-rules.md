---
title: Metadata rules
description: Correct the title, artist and album of new listens with literal or regular expression rules and a preview.
---

A metadata rule corrects text that a player sends in the same way every time,
such as ` [Official Video]` at the end of a title or ` - Topic` after an artist
name. The rules belong to the server: one list applies to every listening
profile, and only administrators can see and change it. Open **Server
configuration → Metadata rules**.

## Write a rule

| Choice | Options |
| --- | --- |
| Field | Title, artist or album |
| Action | Replace exact value, remove prefix, remove suffix, or regular expression |
| Origin | Empty for every player, or the exact player or client name |

The first three actions compare text literally. Capital letters and spaces
count, and there are no wildcards. To remove ` [Official Video]` without
leaving a trailing space, type the space before the bracket. When the text
varies, such as a year after "Remastered", use a
[regular expression](#regular-expressions).

Rules run from top to bottom, and each one receives the result of the previous
one. Use **Move up** and **Move down** to change the order. A change that would
leave a field empty, or with spaces only, is skipped. A rule never fills a field
the listen does not have.

An artist rule runs on the artist text and on each name of the artist list,
separately. If it would turn two artists that carry identifiers into one name,
the artist text stays as received.

The server holds up to 50 rules, with up to 200 characters in each text.

## Regular expressions

A regular expression rule finds text by a pattern instead of an exact value.
Every part of the field that matches is replaced by the **Replacement**, or
removed when the replacement is empty. Spaces left at the start or end are
then trimmed.

TuneTrail uses Go's [RE2 syntax](https://github.com/google/re2/wiki/Syntax),
which always runs quickly, whatever the text. The pieces you need most:

| Piece | Meaning | Example |
| --- | --- | --- |
| `(?i)` at the start | Ignore capital letters | `(?i)remaster` finds `Remaster` and `REMASTER` |
| `\s` | One space | `\s*` is any number of spaces, `\s+` at least one |
| `\d{4}` | Four digits, such as a year | `Remastered \d{4}` |
| `?` | The piece before it is optional | `remaster(ed)?` finds `remaster` and `remastered` |
| `(a\|b)` | Either `a` or `b` | `(remaster\|deluxe)` |
| `[(\[]` | One of the characters listed | an opening parenthesis or bracket |
| `[^)]*` | Any text up to a closing parenthesis | |
| `$` and `^` | End and start of the field | anchor a suffix with `$` |
| `\(` `\)` `\[` `\.` | The character itself | `\(Live\)` |

The replacement is inserted as typed: `$1` is not expanded. A pattern that
does not compile, or that would match empty text (such as `a*`), is refused.
The pattern and the replacement hold up to 200 characters.

Tips:

- Anchor suffixes with `$`, so the pattern only touches the end of the field.
- Keep patterns narrow and try them with **Preview** before turning them on.
- Test a pattern on sample text in a site such as [regex101](https://regex101.com)
  with the Golang flavor selected.

## Remaster and deluxe editions

Streaming services often add the edition to the title or the album, so the same
song or album appears more than once. These rules make new listens join the
original entry. Create each one, preview it, then turn it on.

| Field | Pattern | Received | Becomes |
| --- | --- | --- | --- |
| Title | `(?i)\s+-\s+(\d{4}\s+)?remaster(ed)?(\s+\d{4})?(\s+version)?$` | `Here Comes the Sun - Remastered 2009` | `Here Comes the Sun` |
| | | `Dreams - 2004 Remaster` | `Dreams` |
| Title | `(?i)\s*[(\[](\d{4}\s+)?remaster(ed)?(\s+\d{4})?(\s+version)?[)\]]$` | `Song (Remastered 2011)` | `Song` |
| Album | `(?i)\s*[(\[][^)\]]*(remaster\|deluxe)[^)\]]*[)\]]$` | `Abbey Road (Remastered 2019)` | `Abbey Road` |
| | | `Rumours (Super Deluxe Edition)` | `Rumours` |
| | | `Rumours [2004 Remaster]` | `Rumours` |

To remove only one exact form, a literal **Remove suffix** rule with
` (Deluxe Edition)` is enough.

Things to know:

- Only new listens from players change. Listens already in the history keep the
  edition in their text.
- A deluxe album rule also moves its bonus tracks to the base album, because
  the album name becomes the same. Leave the deluxe part out of the album
  pattern if you prefer to keep them apart.
- A live recording with `Live` in its edition, such as `(Live Remaster)`, also
  matches the album pattern above. Recordings with different MusicBrainz IDs are
  never merged by a rule.

## Preview before turning it on

A new or changed rule is off. **Preview** runs the rules that are on, plus the
chosen one, over recent listens that players sent to any profile. Each listen is
compared with the history of its own profile. For each matching listen it shows the received and corrected text, the rules in order, the catalog
entry and the duplicate check, with and without the rules. The preview saves
nothing and does not consult external services, so a result that depends on
MusicBrainz can differ when the listen is processed.

## What changes and what does not

- Rules apply to listens that players send to any profile after the rule is
  turned on. Existing history, file imports and manual listens keep their text.
- The corrected text is used by the catalog, the duplicate check and metadata
  lookups. The catalog is shared, so the resulting name appears there for every
  profile.
- Identifiers such as MBID and ISRC never change and keep priority over text.
  When only the received text matches an existing entry through an identifier or
  an album position, or when the corrected text would leave the listen waiting
  for identification, TuneTrail uses the received text for that listen. The
  preview says when this happens.
- The relay forwards the text received from the player.
- TuneTrail keeps the received submission unchanged. Resending it, or retrying
  its processing, uses the result decided when it first arrived, even if the
  rules changed since.

Turning off or deleting a rule affects only later listens.

## Upgrading from per-profile rules

Before version 4 of the database each profile had its own rules. The upgrade
joins them into the server list: identical rules become one, an administrator's
copy comes first, and only rules an administrator had turned on stay on. Other
rules arrive turned off, so an administrator can preview them before turning
them on. No rule is removed.
