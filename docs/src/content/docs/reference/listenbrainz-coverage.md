---
title: ListenBrainz API coverage
description: Which routes of the official ListenBrainz API TuneTrail implements, and which it does not.
---

TuneTrail speaks the part of the [ListenBrainz API](https://listenbrainz.readthedocs.io/en/latest/users/api/index.html)
that players and dashboards use. This page compares it with the full list of
routes in the official documentation. Of 146 routes, TuneTrail implements 19.

Paths are relative to `/apis/listenbrainz/1` in TuneTrail and to `/1` on the
hosted service. For request and response details of the implemented routes, see
the [dashboard reading API](/reference/dashboard-api/) and the
[scrobbler guide](/guides/scrobbler/#listenbrainz-api-contract).

## Differences that apply to every route

- The user in a path is the profile slug, not a MusicBrainz username.
- A private profile answers only to its own API key. Any other key, or none,
  gets 404. Public profiles ignore the key that was sent.
- Statistics are calculated on demand from the local database, so they never
  come from a background snapshot.
- Requests are limited to 30 per IP (per `/64` network for IPv6) in each 10-second window, shared by all routes.
- Routes that are not implemented answer 404 or 405 in the ListenBrainz error format.

## Core

8 of 13 routes are implemented.

| Route | Status | Notes |
| --- | --- | --- |
| `GET /search/users/` | Implemented | The user is the profile slug. Returns at most 10 profiles; private profiles appear by name only. |
| `POST /submit-listens` | Implemented | Accepted durably and resolved asynchronously. Up to 1000 listens and 10,240,000 bytes per request (HTTP 400 above that). |
| `GET /user/{user}/listens` | Implemented | `inserted_at` is always 0, `recording_msid` is calculated, and only dated history is returned. |
| `GET /user/{user}/listen-count` | Implemented |  |
| `GET /user/{user}/playing-now` | Implemented | Kept in memory; returns at most one listen. |
| `POST /playing-now/delete` | Implemented | The optional `client` protects an entry submitted by another client. An invalid body is 400 even when nothing is playing. |
| `GET /user/{user}/similar-users` | Not implemented | |
| `GET /user/{user}/similar-to/{user}` | Not implemented | |
| `GET /validate-token` | Implemented | Also accepts `?token=`. |
| `POST /delete-listen` | Implemented | Matches on `recording_msid` and `listened_at`. |
| `GET /user/{user}/services` | Not implemented | |
| `GET /latest-import` | Not implemented | |
| `POST /latest-import` | Not implemented | |

## Playlists

None of these 26 routes is implemented. TuneTrail has no playlists.

| Route | Status | Notes |
| --- | --- | --- |
| `GET /user/{user}/playlists` | Not implemented | |
| `GET /user/{user}/playlists/createdfor` | Not implemented | |
| `GET /user/{user}/playlists/collaborator` | Not implemented | |
| `POST /playlist/create` | Not implemented | |
| `GET /playlist/search` | Not implemented | |
| `POST /playlist/edit/{playlist_mbid}` | Not implemented | |
| `GET /playlist/{playlist_mbid}` | Not implemented | |
| `GET /playlist/{playlist_mbid}/xspf` | Not implemented | |
| `POST /playlist/{playlist_mbid}/item/add` | Not implemented | |
| `POST /playlist/{playlist_mbid}/item/add/{offset}` | Not implemented | |
| `POST /playlist/{playlist_mbid}/item/move` | Not implemented | |
| `POST /playlist/{playlist_mbid}/item/delete` | Not implemented | |
| `POST /playlist/{playlist_mbid}/delete` | Not implemented | |
| `POST /playlist/{playlist_mbid}/copy` | Not implemented | |
| `POST /playlist/{playlist_mbid}/tags` | Not implemented | |
| `DELETE /playlist/{playlist_mbid}/tags/{tag}` | Not implemented | |
| `POST /playlist/{playlist_mbid}/export/{service}` | Not implemented | |
| `GET /playlist/import/{service}` | Not implemented | |
| `GET /playlist/import/musicbrainz/collections` | Not implemented | |
| `GET /playlist/spotify/{playlist_id}/tracks` | Not implemented | |
| `GET /playlist/apple_music/{playlist_id}/tracks` | Not implemented | |
| `GET /playlist/soundcloud/{playlist_id}/tracks` | Not implemented | |
| `POST /playlist/export-jspf/{service}` | Not implemented | |
| `GET /user/{user}/playlists/recommendations` | Not implemented | |
| `GET /user/{user}/playlists/search` | Not implemented | |
| `GET /user/{user}/playlists/tags` | Not implemented | |

## Recording feedback and pins

4 of 15 routes are implemented.

| Route | Status | Notes |
| --- | --- | --- |
| `POST /feedback/recording-feedback` | Implemented | Score 1 favorites, -1 rejects, 0 removes. |
| `GET /feedback/user/{user}/get-feedback` | Implemented |  |
| `GET /feedback/recording/{recording_mbid}/get-feedback-mbid` | Not implemented | |
| `GET /feedback/recording/{recording_msid}/get-feedback` | Not implemented | |
| `POST /feedback/user/{user}/get-feedback-for-recordings` | Implemented |  |
| `GET /feedback/user/{user}/get-feedback-for-recordings` | Implemented |  |
| `POST /feedback/import` | Not implemented | |
| `POST /pin` | Not implemented | |
| `POST /pin/unpin` | Not implemented | |
| `POST /pin/delete/{row_id}` | Not implemented | |
| `GET /pin/{row_id}` | Not implemented | |
| `GET /{user}/pins` | Not implemented | |
| `GET /{user}/pins/following` | Not implemented | |
| `GET /{user}/pins/current` | Not implemented | |
| `POST /pin/update/{row_id}` | Not implemented | |

## Statistics

7 of 25 routes are implemented.

| Route | Status | Notes |
| --- | --- | --- |
| `GET /stats/user/{user}/artists` | Implemented |  |
| `GET /stats/user/{user}/releases` | Implemented |  |
| `GET /stats/user/{user}/release-groups` | Not implemented | |
| `GET /stats/user/{user}/recordings` | Implemented |  |
| `GET /stats/user/{user}/listening-activity` | Implemented |  |
| `GET /stats/user/{user}/artist-activity` | Not implemented | |
| `GET /stats/user/{user}/era-activity` | Not implemented | |
| `GET /stats/user/{user}/genre-activity` | Implemented | Built only from genres already enriched; rows have no `source` field. |
| `GET /stats/user/{user}/artist-evolution-activity` | Implemented |  |
| `GET /stats/user/{user}/daily-activity` | Implemented |  |
| `GET /stats/user/{user}/artist-map` | Not implemented | |
| `GET /stats/artist/{artist_mbid}/listeners` | Not implemented | |
| `GET /stats/release-group/{release_group_mbid}/listeners` | Not implemented | |
| `GET /stats/sitewide/artists` | Not implemented | |
| `GET /stats/sitewide/releases` | Not implemented | |
| `GET /stats/sitewide/release-groups` | Not implemented | |
| `GET /stats/sitewide/recordings` | Not implemented | |
| `GET /stats/sitewide/listening-activity` | Not implemented | |
| `GET /stats/sitewide/artist-activity` | Not implemented | |
| `GET /stats/sitewide/era-activity` | Not implemented | |
| `GET /stats/sitewide/artist-evolution-activity` | Not implemented | |
| `GET /stats/sitewide/artist-map` | Not implemented | |
| `GET /stats/user/{user}/year-in-music/{year}` | Not implemented | |
| `GET /stats/user/{user}/year-in-music` | Not implemented | |
| `GET /stats/user/{user}/year-in-music/legacy/{year}` | Not implemented | |

## Social

None of these 16 routes is implemented. TuneTrail profiles are independent; there is no following or timeline.

| Route | Status | Notes |
| --- | --- | --- |
| `POST /user/{user}/timeline-event/create/recording` | Not implemented | |
| `POST /user/{user}/timeline-event/create/notification` | Not implemented | |
| `POST /user/{user}/timeline-event/create/review` | Not implemented | |
| `GET /user/{user}/feed/events` | Not implemented | |
| `GET /user/{user}/feed/events/{event_id}` | Not implemented | |
| `GET /user/{user}/feed/events/listens/following` | Not implemented | |
| `GET /user/{user}/feed/events/listens/similar` | Not implemented | |
| `POST /user/{user}/feed/events/delete` | Not implemented | |
| `POST /user/{user}/feed/events/hide` | Not implemented | |
| `POST /user/{user}/feed/events/unhide` | Not implemented | |
| `POST /user/{user}/timeline-event/create/recommend-personal` | Not implemented | |
| `POST /user/{user}/timeline-event/create/thanks` | Not implemented | |
| `GET /user/{user}/followers` | Not implemented | |
| `GET /user/{user}/following` | Not implemented | |
| `POST /user/{user}/follow` | Not implemented | |
| `POST /user/{user}/unfollow` | Not implemented | |

## Popularity

None of these 6 routes is implemented. Needs listens from many users.

| Route | Status | Notes |
| --- | --- | --- |
| `GET /popularity/top-recordings-for-artist/{artist_mbid}` | Not implemented | |
| `GET /popularity/top-release-groups-for-artist/{artist_mbid}` | Not implemented | |
| `POST /popularity/recording` | Not implemented | |
| `POST /popularity/artist` | Not implemented | |
| `POST /popularity/release` | Not implemented | |
| `POST /popularity/release-group` | Not implemented | |

## Metadata

None of these 8 routes is implemented. TuneTrail queries MusicBrainz directly when it enriches metadata.

| Route | Status | Notes |
| --- | --- | --- |
| `GET /metadata/recording/` | Not implemented | |
| `POST /metadata/recording/` | Not implemented | |
| `GET /metadata/release_group/` | Not implemented | |
| `GET /metadata/lookup/` | Not implemented | |
| `POST /metadata/lookup/` | Not implemented | |
| `POST /metadata/submit_manual_mapping/` | Not implemented | |
| `GET /metadata/get_manual_mapping/` | Not implemented | |
| `GET /metadata/artist/` | Not implemented | |

## Recommendations

None of these 5 routes is implemented. Needs a model trained on many users.

| Route | Status | Notes |
| --- | --- | --- |
| `GET /cf/recommendation/user/{user}/recording` | Not implemented | |
| `POST /recommendation/feedback/submit` | Not implemented | |
| `POST /recommendation/feedback/delete` | Not implemented | |
| `GET /recommendation/feedback/user/{user}` | Not implemented | |
| `GET /recommendation/feedback/user/{user}/recordings` | Not implemented | |

## Generated art

None of these 7 routes is implemented. Not exposed as an API. Rewind share cards are generated in the web interface.

| Route | Status | Notes |
| --- | --- | --- |
| `POST /art/grid/` | Not implemented | |
| `GET /art/grid-stats/{user}/{time_range}/{dimension}/{layout}/{image_size}` | Not implemented | |
| `GET /art/artist-grid/{artist_mbid}/{dimension}/{layout}/{image_size}` | Not implemented | |
| `GET /art/{custom_name}/{user}/{time_range}/{image_size}` | Not implemented | |
| `GET /art/year-in-music/{year}/{user}` | Not implemented | |
| `POST /art/playlist/{playlist_mbid}/{dimension}/{layout}` | Not implemented | |
| `GET /art/playlist/{playlist_mbid}/opengraph/` | Not implemented | |

## Account settings

None of these 4 routes is implemented. These live in My account.

| Route | Status | Notes |
| --- | --- | --- |
| `POST /settings/flair` | Not implemented | |
| `POST /settings/timezone` | Not implemented | |
| `POST /settings/troi` | Not implemented | |
| `POST /settings/brainzplayer` | Not implemented | |

## Data export

None of these 5 routes is implemented. TuneTrail has its own export at `/apis/tunetrail/v1/export` and in My account.

| Route | Status | Notes |
| --- | --- | --- |
| `POST /export/` | Not implemented | |
| `GET /export/list` | Not implemented | |
| `GET /export/{export_id}` | Not implemented | |
| `GET /export/{export_id}/download` | Not implemented | |
| `POST /export/{export_id}/delete` | Not implemented | |

## Site features and status

None of these 12 routes is implemented. Belong to the hosted service. `/apis/tunetrail/v1/health` reports readiness.

| Route | Status | Notes |
| --- | --- | --- |
| `GET /user/{user}/fresh_releases` | Not implemented | |
| `GET /explore/fresh-releases/` | Not implemented | |
| `GET /explore/color/{color}` | Not implemented | |
| `GET /explore/lb-radio` | Not implemented | |
| `GET /donors/recent` | Not implemented | |
| `GET /donors/biggest` | Not implemented | |
| `GET /donors/all-flairs` | Not implemented | |
| `GET /status/get-dump-info` | Not implemented | |
| `GET /status/service-status` | Not implemented | |
| `GET /status/playlist-status` | Not implemented | |
| `GET /lb-radio/tags` | Not implemented | |
| `GET /lb-radio/artist/{seed_artist_mbid}` | Not implemented | |

## BrainzPlayer

None of these 4 routes is implemented. Belong to the hosted BrainzPlayer.

| Route | Status | Notes |
| --- | --- | --- |
| `POST /player/` | Not implemented | |
| `POST /player/release/{release_mbid}/` | Not implemented | |
| `GET /player/` | Not implemented | |
| `GET /player/{path}/` | Not implemented | |

## Other routes in TuneTrail

TuneTrail also has its own API under `/apis/tunetrail/v1`: the key-based
`/stats` and `/listens` reads, profile discovery, export, relay controls and
`/health`. They are described in the [dashboard reading API](/reference/dashboard-api/).
