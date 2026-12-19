---
title: Recording feedback and favorites
description: Portable profile-scoped favorites through the web and ListenBrainz API.
---

The track page offers **Add favorite** and **Remove favorite** to the profile's
manager. Hearts in lists are read-only. The sidebar's **Favorites** page includes
preferences **not listened to yet**. Rejection is available only through the API.

All paths below are relative to `/apis/listenbrainz/1`.

- `POST /feedback/recording-feedback`: token required, writes only its profile.
  Body: `{"recording_mbid":"UUID","score":1}` or `recording_msid` instead.
  Score 1 favorites, -1 rejects, 0 removes. Unknown fields, missing score,
  invalid UUIDs and other scores return 400; invalid credentials return 401.
  Success is `{"status":"ok"}`.
- `GET /feedback/user/{slug}/get-feedback`: `count` defaults to 25 (maximum
  1000), `offset` defaults to 0, `score=1|-1` filters, `metadata=true` adds
  title, artist and release from that profile's heard catalog.
  Response: `{"feedback":[{"recording_mbid":"UUID","recording_msid":null,
  "score":1,"created":1700000000,"user_id":"slug"}],"count":1,
  "total_count":1,"offset":0}`. Order is newest first with stable identity ties.
- `GET` or `POST /feedback/user/{slug}/get-feedback-for-recordings`: use
  `recording_mbids` and/or `recording_msids` (comma-separated query strings or
  JSON arrays). Returns `{"feedback":[...]}`, including score 0 for unset IDs.

Read access follows the statistics policy: public profiles are readable;
private profiles require their own API key. Denied and unknown profiles return
404. Errors use the common ListenBrainz `{"code":400,"error":"..."}` format.
Cross-user feedback and feedback import routes remain unavailable.

An MBID is accepted before any listen exists. An MSID matching a listen of this
profile resolves to its MBID when known, otherwise the preference stays keyed by
MSID. Unknown MSIDs are also accepted. If both IDs are provided, MBID wins.
No MSID history table is created. Editing catalog metadata can change the
[calculated MSID](/reference/recording-msid), leaving the old favorite without a
matching listen. Adding or correcting an MBID does not rewrite old preferences.
Deleting listens or merging catalog entries does not delete feedback.

[Archive version 4](/guides/importing/#favorites-in-version-4) exports and restores
preferences, including those without listens. Versions 1 to 3 remain readable.

The endpoint shapes follow the [ListenBrainz recording feedback contract](https://listenbrainz.readthedocs.io/en/latest/users/api/recordings.html).
