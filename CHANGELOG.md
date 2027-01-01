# Changelog

## [Unreleased]

### Changed

- **Behind a reverse proxy, set the new `TUNETRAIL_TRUSTED_PROXIES`** to the proxy's address; until then, everyone behind it shares the same limits for sign-in, API requests and live updates (#115).
- Artist and album pages wait longer between repeated automatic searches when no image is found (#114).
- File imports match artist names that differ only in letter case faster on large catalogs (#114).
- Large ListenBrainz reconciliation imports use less CPU and memory while waiting for listens to be processed (#114).
- The ListenBrainz reconciliation page compares large histories faster when the listens include album names: in a test with 100,000 listens, a first import took about 3 seconds instead of 31 (#161).
- The ListenBrainz reconciliation page also compares large histories without album names faster: in a test with 100,000 listens, the comparison took about 2 seconds instead of more than 4 minutes (#165).
- An idle server wakes up about half as often, because the task that runs ListenBrainz reconciliation imports now sleeps until you confirm one (#156).
- The Docker health check, which runs every 30 seconds, uses much less CPU, because it no longer prepares a password hash that only sign-in needs (#156).

### Fixed

- The Subsonic connection test identifies itself as TuneTrail so it works through proxies that reject Go's default client (#167).
- Catalog edits and ListenBrainz listen deletions no longer fail when another database write commits at the same time (#148).
- Merges, and new tracks that have a MusicBrainz recording ID, no longer fail when another database write commits at the same time. Confirming a merge, a separation or a deletion of listens no longer asks for a new review when that write did not change the reviewed data; for merges and separations, that data is still the whole catalog and history (#164).
- Image downloads identify themselves as TuneTrail so hosts such as Wikimedia can serve covers added by URL (#145).
- MusicBrainz enrichment allows more time for slow responses and retries timed-out requests without using up metadata attempts (#149).
- Last.fm image lookups use HTTPS and stop until the next restart if the key requires Last.fm Pro. TuneTrail logs one warning and continues using other image sources (#116).
- The configuration reference now says that Subsonic lookups also cover existing history, and how to pause them (#151).

### Security

- Sign-in attempts are now limited by client address, so one client can no longer keep everyone else from signing in, and client addresses in request headers are accepted only from proxies you trust (#115).

### Removed

- The `TUNETRAIL_FETCH_IMAGES_DURING_IMPORT` setting, which had no effect; a server that still defines it starts normally, and you can delete it from your configuration (#155).

## [0.3.0] - 2026-12-31

Happy New Year, and thank you for listening with TuneTrail!

This version adds sign-in to Navidrome with an API key, shows Now playing at once and does much less work when idle. The database schema does not change.

**Navidrome API key:** paste a key created in Navidrome instead of using a username and password. It works in Server configuration and in `conf.toml`, on servers that support OpenSubsonic API keys, such as recent versions of Navidrome (#97).

**Navidrome problems no longer stop the server:** TuneTrail now starts and accepts listens when Navidrome is unavailable or its settings are wrong. The log says what is wrong, such as a missing setting, a refused connection or a wrong password. When Navidrome was only offline, its images and metadata work again once it returns, without a restart (#100, #154).

**Now playing:** a new track appears at once with the player's own title, artist and album, and its cover and links follow. It now uses the same rules as your history, so it no longer creates duplicates (#102, #152).

**Less work when idle:** an idle server now makes about 80% fewer database queries and uses over 40% less CPU than 0.2.0 (#101). In a test with 400 processed listens and nobody connected:

| Idle server | 0.2.0 | 0.3.0 |
| --- | ---: | ---: |
| Database queries by background tasks, per minute | 72 | 14 |
| CPU, percent of one core | 0.111% | 0.063% |
| Process wakeups per second | 22.3 | 12.4 |

**Large histories:** with 200,000 generated listens, loading the data of Home for "All time" after a new listen drops from 2.9 s to 1.2 s. Small histories stay as fast as before (#108).

**New version notice:** signed-in accounts see a bar when a newer version is available. The server asks GitHub once a day, and the check can be turned off (#141).

**Before updating:** `TUNETRAIL_ARTIST_SEPARATORS_REGEX` was removed. If you set it, you can delete it from your configuration (#152).

### Added

- Signed-in accounts see a bar below the profile header when a newer TuneTrail version is available; the server asks GitHub once a day, sending only its version, and the check can be turned off in Server configuration (#141).
- Server configuration and `conf.toml` accept a Navidrome API key as the Subsonic parameters, and the credentials dialog offers it beside the username and password (#97).

### Changed

- Now playing chooses and creates tracks with the same rules as listens, so it no longer adds duplicate tracks or artists; a guest written only in the text, as in "Song (feat. Guest)", stays in the text, while artists sent as a list are all credited (#152).
- Imported listens are processed as soon as they are saved, without the previous limit of 32 per second (#101).
- Relayed listens and token tests now identify TuneTrail with its version and public project address (#96).
- Now playing appears at once, even when MusicBrainz or an image source is slow: a track that is new to the catalog first shows the player's own title, artist and album, and its cover and links appear by themselves when they are found (#102).
- Home opens faster on large listening histories, most of all for "All time" after a new listen, because its sections load together (#108).

### Fixed

- Logs above the debug level no longer include artist, album or track names from image and duration lookups; they show the catalog ID instead (#153).
- Image lookup warns that no providers are enabled only when none are configured for that type of image (#109).
- TuneTrail automatically clears expired sign-ins and removes unprotected variants of invalid receipts after 90 days (#103).
- Artist photo searches use MusicBrainz IDs when available to distinguish artists with the same name (#104).
- TuneTrail starts and accepts listens while Navidrome is unavailable and uses its images and metadata again once it returns (#100).
- Wrong or incomplete Subsonic settings no longer stop the server: it starts without Navidrome, and the log says what is wrong, such as a missing setting, a refused connection or a wrong password (#154).
- The Subsonic connection test and image search no longer send the protocol version twice or fail when the parameters start with `?` (#97).
- Debug logs no longer include artist image addresses returned by the Subsonic server, which could carry its credentials (#97).
- The mobile navigation labels no longer overlap when the text size is enlarged (#97).

### Removed

- The `TUNETRAIL_ARTIST_SEPARATORS_REGEX` setting, which only split artist names in Now playing; a server that still defines it starts normally and mentions it in the log (#152).

## [0.2.0] - 2026-12-28

This version changes how metadata is collected after an import (#85). The database schema does not change.

**Before:** each track was looked up on its own, even when the whole album was in the import. For an album with 12 tracks, TuneTrail asked Navidrome for the same album 12 times and searched MusicBrainz at least once per track.

**Now:** the album comes first, and its tracks use the same answer. For the same 12 tracks, Navidrome is asked for the album once. When MusicBrainz identifies the album, one request brings the album and its track list. Only tracks that the album does not identify are searched one by one.

In a test with a generated history of 12,243 tracks and 1,290 albums:

| Requests | Before | Now |
| --- | ---: | ---: |
| Navidrome, all requests | 34,530 | 23,434 |
| Navidrome, album requests | 9,798 | 1,032 |
| MusicBrainz | 16,841 | 4,607 |

At one request per second, the MusicBrainz part drops from about 4 h 41 min to 1 h 17 min. The gain in your library depends on its tags and on how many albums have several editions.

TuneTrail began as a fork of Koito, and this and earlier versions fix many bugs reported there, such as:

- artist names split at "and" (Timbaland became "Timbal");
- secondary track names ignored, which created duplicate tracks;
- album covers taken from another artist's album with the same title;
- imports in the wrong format reported as successful;
- active days counted in UTC instead of the local time zone;
- hours of repeated image searches at every start.

### Changed

- The Favorites page and the feedback calls of ListenBrainz-compatible apps answer faster on large listening histories (#67).
- The server closes a connection that takes more than 10 seconds to send its request headers, or that stays idle for 3 minutes; live updates, imports and downloads have no time limit (#91).
- The data, import and cover folders that the server creates are now private to its own account; existing folders keep their permissions (#91).

### Fixed

- Now Playing keeps featured band names whole when the catalog has an exact match, including names such as Florence and the Machine (#93).
- The Images list in Health also shows artists and albums whose image file is not on this server or whose image address no longer works, with the reason; searching again first tries the address the image came from (#18).
- The result of an action in the artist, album and track dialogs appears once instead of twice (#18).
- Listens held by an ambiguous album or track appear automatically when the catalog can identify their album and match or add their track (#23).
- Featured artists with "and" inside the name, such as Timbaland, Brandy or Ariana Grande, are no longer split into wrong artists (#70).
- Searching for an artist or album lists the exact name first, then alternative names and names that start with the text; the search page and the merge screens now show up to 50 of each instead of 8, and `%` and `_` are matched literally (#68).
- Now Playing finds renamed or merged albums and recognizes any credited artist, while Now Playing and listens prefer a unique primary name when aliases overlap (#88).
- Album merge reviews explain when listens received through the ListenBrainz API prevent a merge, and offer the other direction when it works (#73).
- Startup tasks that fail, such as the search for missing covers, now leave an error in the server log instead of ending silently (#86).
- A negative track length in an imported file, or an invalid one in a MusicBrainz answer, is now treated as unknown instead of being saved as a wrong value (#91).

## [0.1.19] - 2026-12-23

### Fixed

- Artist merges preserve old names as aliases so new listens can still match the surviving artist (#72).

## [0.1.18] - 2026-12-23

### Changed

- Moving between pages feels immediate: the new page appears at once instead of fading in over a quarter of a second (#81).

## [0.1.17] - 2026-12-23

### Added

- New `trace` log level, below `debug`, that adds the timed SQL statements of each request. Debug logs now include minute-by-minute database and wakeup counts for background workers (#65).

## [0.1.16] - 2026-12-23

### Changed

- The top recordings, top releases and genre activity that ListenBrainz-compatible apps request answer two to four times faster on large listening histories (#63).

## [0.1.15] - 2026-12-23

### Fixed

- Switching profiles on the Rewind share page opens the share page of the other profile with the same choices instead of an error (#64).

## [0.1.14] - 2026-12-23

### Changed

- Looking up feedback for specific recordings is faster on large listening histories (#62).

## [0.1.13] - 2026-12-22

### Changed

- Reopening the Rewind share page is faster (#61).

## [0.1.12] - 2026-12-22

### Changed

- Artist pages and the album ranking of one artist open in a fraction of a second on large listening histories instead of taking several seconds (#60).

## [0.1.11] - 2026-12-22

### Changed

- Reopening the all-time profile page is several times faster while its listening history has not changed (#56).

## [0.1.10] - 2026-12-22

### Changed

- Opening a profile avoids a redundant reload when browser preferences match the page and opens only one live event stream (#55).

### Fixed

- Returning visitors with an older time zone cookie now see their history in their own time zone instead of the server's time zone (#55).

## [0.1.9] - 2026-12-22

### Changed

- TuneTrail checks the listening history less often while fetching metadata for new listens (#54).

## [0.1.8] - 2026-12-22

### Changed

- Metadata enrichment uses less CPU on large libraries when processing new listens and retrying failed lookups (ISSUE-403).

## [0.1.7] - 2026-12-22

### Added

- Players can clear "Now playing" when playback pauses or stops, through the ListenBrainz-compatible `POST /apis/listenbrainz/1/playing-now/delete` (ISSUE-394).

## [0.1.6] - 2026-12-22

### Fixed

- Tracks keep their metadata retries when MusicBrainz is overloaded: a refused request is repeated after the wait the server asks for, and if refusals continue the retries pause for up to five minutes without using up attempts (ISSUE-402).
- Metadata is found again for tracks, albums and artists whose MusicBrainz ID was merged into another one (ISSUE-402).

## [0.1.5] - 2026-12-22

### Fixed

- An idle server with a large history no longer keeps one CPU core busy: the search for history tracks still waiting for metadata now takes milliseconds instead of reading the whole event history of the profile for every listen (ISSUE-401).

## [0.1.4] - 2026-12-22

### Fixed

- An idle server now uses almost no CPU: relay delivery and metadata enrichment start when there is work, or when a retry is due, instead of checking the database several times per second (ISSUE-400).

## [0.1.3] - 2026-12-21

### Fixed

- Artist, album and track pages have their layout again: a broken stylesheet rule made the browser discard all their styles (ISSUE-399).

## [0.1.2] - 2026-12-21

### Fixed

- Metadata lookups that keep failing no longer stall history enrichment or delay new listens: new work goes first, a failing track is retried at most five more times with growing delays (1 minute to 12 hours), and each failure is logged with a short reason; ingestion health no longer says failed tracks are awaiting a retry (ISSUE-397).

## [0.1.1] - 2026-12-21

### Fixed

- Home page awards no longer fail with "database is locked" when something else, such as metadata enrichment, writes to the database while they load (ISSUE-398).

## [0.1.0] - 2026-12-19

### Changed

- First release of the 0.1 line, with a public documentation site and a live demo. The application is the same as 0.0.236.

## [0.0.236] - 2026-12-19

### Changed

- Ingestion health and the genre, decade and country views load faster on large histories: the list of missing metadata reads each page in one pass, and charts and statistics are recomputed only when the data they show changes, not after relay deliveries, sign-ins or background enrichment bookkeeping (ISSUE-395).

## [0.0.235] - 2026-12-19

### Fixed

- "Now playing" expires by the same duration it shows, preferring the player's over the catalog's, and a repeated notification of the same track is ignored, as in ListenBrainz (ISSUE-393).

## [0.0.234] - 2026-12-19

### Added

- Network displays can keep a live event stream open at `/apis/tunetrail/v1/display/events` and are told as soon as the track changes or ends, instead of polling (ISSUE-392).

## [0.0.233] - 2026-12-18

### Added

- Network displays such as LED panels can read what a profile is playing and its 64×64 cover at `/apis/tunetrail/v1/display`; public profiles need no key, private ones use one of their API keys (ISSUE-389).

## [0.0.232] - 2026-12-18

### Changed

- The "Now playing" block takes its colour from the album cover in every theme, custom themes included, not only pearl and yuu (ISSUE-391).

## [0.0.231] - 2026-12-17

### Removed

- The Rewind page no longer shows the Listening fingerprint section; it remains on Home (ISSUE-375).

## [0.0.230] - 2026-12-17

### Fixed

- The Health page no longer takes minutes to load on large libraries: the enrichment progress query now reads ingest events through their per-track index instead of rescanning the whole profile for every track (ISSUE-377).

## [0.0.229] - 2026-12-16

### Added

- The Rewind share page has a new "Extras" block with three cards: genre flow (genre families by month), phases of obsession (the artists that dominated each stretch of the period) and origins (a tile map of artist countries). A card that the period cannot fill states why, with the real numbers (ISSUE-367).
- The genres ranking now shows the genre flow under the list, and the countries ranking shows the origins map, both following the selected period (ISSUE-367).
- New page `/<slug>/obsessions` with the phases of obsession for the selected period, linked from the artists ranking and from the Rewind Extras (ISSUE-367).

### Changed

- The listening heatmap on Home and on artist, album and track pages now scales to your own history (the 95th percentile of your listening days) instead of a fixed number of plays, so small and large libraries both show contrast (ISSUE-367).
- The listening clock now shows the peak hour and its play count in the centre and highlights the peak spoke (ISSUE-367).

## [0.0.228] - 2026-12-16

### Added

- In the pearl and yuu themes, the "Now playing" block takes a colour from the album cover and fades to the next one when the track changes (no animation with reduced motion). Covers without a usable colour, and every other theme, keep the current look (ISSUE-366).
- The Rewind share page has a "Recut" set: a year poster, the top track, the top records and the top five artists, each with a band of cover colours, plus an album collage (3×3 to 5×5) that is only offered with at least nine albums that have a cover. The monthly card takes the colour of its top cover, and every card image now has a text alternative with its data (ISSUE-366).

## [0.0.227] - 2026-12-16

### Added

- The history page has three tabs: List, Covers (one wall of covers per day, up to 600 per page, with links to jump between days) and Sessions (one card per listening session of two or more tracks, newest or longest first, which opens to show its tracks). The tabs keep the chosen period and filters; Sessions is not offered for a list filtered by artist, album or track (ISSUE-368).
- "Worth rediscovering" on the Home also lists artists that vanished: ten or more dated plays and none in six months, with their busiest 30 days, the months of silence and a chart of plays over time. They show only while the profile has listened in the last 30 days, and hiding the section hides them too (ISSUE-368).
- The More (+) menu links to the history ("History"), before Favorites, with its own headphones icon; the navigation bar is unchanged (ISSUE-368).

## [0.0.226] - 2026-12-16

### Fixed

- The metadata edit search list now offers MusicBrainz again; only Navidrome was listed because the MusicBrainz source lost its search capability behind its timeout wrapper (ISSUE-369).

### Changed

- The interface now says "achievements" instead of "milestones" in English and "conquistas" instead of "marcos" in Brazilian Portuguese (navigation, page title and the "View achievements" link). The `/<slug>/milestones` URL is unchanged.

## [0.0.225] - 2026-12-15

### Changed

- The container image is now based on a pinned Alpine 3.25 instead of Debian slim: about half the download (59 to 30 MB compressed) and a third of the disk space (159 to 54 MB), without curl. It still runs as root, so existing volumes and automatic updates keep working (ISSUE-365).

## [0.0.224] - 2026-12-15

### Added

- Home shows the two newest earned family badges with a collapsed collection link; the milestones page lists permanent awards with retroactive dates and track/album Gold, Platinum and Diamond certifications. Schema version 8 adds only `profile_achievements` and `profile_certifications` (ISSUE-303).

### Changed

- Favorites moved from the main navigation bar to the More (+) menu, and the menu groups items by use (content, appearance and About, account, administration) with thin dividers instead of visible headings; the headings stay for screen readers (ISSUE-303).

## [0.0.223] - 2026-12-15

### Added

- The ListenBrainz API serves GET /1/stats/user/{user}/daily-activity, a complete Monday..Sunday grid of 24 UTC hours with zero-filled cells over the ranking calendar periods (ISSUE-350).
- The ListenBrainz API serves GET /1/stats/user/{user}/genre-activity, the profile's enriched genres per UTC hour (top ten per hour, no source field); coverage is partial and the vocabulary mixes MusicBrainz, Navidrome and manual genres (ISSUE-350).

### Fixed

- GET /1/stats/user/{user}/artist-evolution-activity now uses the same calendar periods as the other statistics (the generic stats selector) instead of the listening-activity comparison windows (ISSUE-350).

## [0.0.222] - 2026-12-15

- No user-visible changes (ISSUE-363).

## [0.0.221] - 2026-12-15

### Changed

- When the server migrates an existing database, the startup log shows one highlighted warning with the current and target schema versions and the path of the `tunetrail.db.pre-upgrade-*.bak` copy; nothing is logged without a migration or on a new install (ISSUE-362).

## [0.0.220] - 2026-12-14

### Added

- The ListenBrainz API serves GET /1/search/users: a public directory that matches profile slugs case-insensitively, lists at most ten users in stable order, treats LIKE wildcards literally, and shows private profiles by name only — their data still requires the profile's own token (ISSUE-352).
- The ListenBrainz API serves GET /1/stats/user/{user}/artist-evolution-activity: listen counts per artist and time unit (weekdays, month days, month names or calendar years, following the range), computed from SQLite with the same windows and privacy gate as the other statistics (ISSUE-352).

## [0.0.219] - 2026-12-14

### Added

- Administrators get an Images tab in Health that lists artists and albums without an image, and can search an image again from the list or the artwork task; uploads are never replaced (ISSUE-308).

## [0.0.218] - 2026-12-14

### Added

- The ListenBrainz API accepts POST /1/delete-listen: apps like Pano Scrobbler can delete the profile's listens that match the submitted recording MSID and timestamp, using the same key they submit with (ISSUE-353).

## [0.0.217] - 2026-12-14

### Changed

- Show album and total duration in a centered Now Playing card, with live updates for changes to the same track (ISSUE-356).

## [0.0.216] - 2026-12-14

### Fixed

- Reported software uses distinct chart colors in every theme, correct singular labels for Others, and combines names that differ only in letter case (ISSUE-354).

## [0.0.215] - 2026-12-14

### Added

- Home adds period comparisons, period facts and a listening fingerprint compared with the average of all profiles (protected ones included), consistent headings, compact chart tooltips and proportional all-time quick-fact bars (ISSUE-315).

## [0.0.214] - 2026-12-14

### Fixed

- Profile pages and the favorite button no longer take seconds on a large history once a recording is a favorite (ISSUE-360).

## [0.0.213] - 2026-12-14

### Added

- My account has a new Home page tab to choose which Home sections you and your visitors see; back up your database before upgrading, because it gains a column and going back to an older version requires that backup (ISSUE-359).

## [0.0.212] - 2026-12-14

### Fixed

- ListenBrainz submissions and imports split a comma-joined artist credit like "A, B" into separate artists only when Spotify artist IDs confirm one ID per name; without matching IDs the credit stays whole, so names like "Tyler, The Creator" are preserved (ISSUE-299).

## [0.0.211] - 2026-12-14

- No user-visible changes (ISSUE-329).

## [0.0.210] - 2026-12-14

- No user-visible changes (ISSUE-328).

## [0.0.209] - 2026-12-13

- No user-visible changes (ISSUE-327).

## [0.0.208] - 2026-12-13

- No user-visible changes (ISSUE-326).

## [0.0.207] - 2026-12-13

### Added

- The home page has a "Worth rediscovering" section above "Last played": up to five tracks with at least ten dated plays that you have not heard for six months, with cover, play count and last date. It covers your whole history, needs no setting, and on very large histories it may first appear on a later visit (ISSUE-301).

## [0.0.206] - 2026-12-13

- Favorite hearts now precede track names, and listening menus can add or remove favorites while keeping the current list and filters (ISSUE-357).

## [0.0.205] - 2026-12-13

### Fixed

- Pano Scrobbler reads more of the profile: artist charts now carry `artist_mbids` (the field the app reads), history listens include the full `mbid_mapping` so album art and artist MBIDs appear in the recent list, and the playing-now endpoint echoes the submitted `track_metadata` verbatim, completing only missing fields from the catalog; on a public profile, anyone reading now-playing sees every field the app sent (ISSUE-291).

## [0.0.204] - 2026-12-13

### Added

- Favorite tracks in the web interface or through ListenBrainz recording feedback, with profile privacy and archive export/restore support; exports now use version 4 and cannot be restored by earlier TuneTrail releases (ISSUE-310).

## [0.0.203] - 2026-12-13

### Removed

- **Breaking:** scoped summary, search, first-activity and catalog/interest/aliases/credits reads, plus relay GET/PUT/DELETE and POST test under `/apis/tunetrail/v1/profiles/{slug}`, now return 404; use browser rewind/search/entity pages, administration edit/relay forms and ListenBrainz history `payload.oldest_listen_ts` instead; relay permissions and resume remain available (ISSUE-351).

## [0.0.202] - 2026-12-13

### Added

- Home: a "Reported software" distribution groups the selected period by the player/client declared on each listen, as one stacked bar with an always-visible legend (Top 5, Others and a neutral "Not informed") and a complete values table with percentages; unknown client names stay as plain escaped text and no schema or configuration change is required (ISSUE-302).

## [0.0.201] - 2026-12-13

- No user-visible changes (ISSUE-343).

## [0.0.200] - 2026-12-13

### Changed

- **Breaking:** all remaining `/apis/web/v1` routes move to `/apis/tunetrail/v1` with unchanged contracts; old URLs return 404 without redirects, so update manually configured healthchecks and monitors to `/apis/tunetrail/v1/health` (ISSUE-345).

## [0.0.199] - 2026-12-12

### Removed

- **Breaking:** legacy `/apis/web/v1` top artists/tracks/albums, listen-activity and now-playing reads (with or without slug), plus profile listens, return 404; use ListenBrainz artists/recordings/releases, listening-activity, playing-now and user listens respectively (ISSUE-333).
- **Breaking:** slugless summary, search, first-activity and catalog/interest/aliases/child-artists reads return 404; use their retained `/apis/web/v1/profiles/{slug}/...` forms pending ISSUE-345 (ISSUE-333).

## [0.0.198] - 2026-12-12

### Removed

- **Breaking:** removed legacy REST authentication, account/profile management, API keys, avatar/import and listen editing, catalog edits/aliases/images/merges, and `DELETE /data` under `/apis/web/v1`; use the administration forms at `/admin` (sign in via `/login` or `/admin/login` with CSRF protection), including Undo merge; reads, export and the seven authenticated relay routes remain available (ISSUE-332).

## [0.0.197] - 2026-12-12

### Fixed

- The same two tracks can be merged again after one of them was separated; undoing the new merge returns to the separated state, and a separated track is no longer moved back by the undo of an older merge (ISSUE-349).

## [0.0.196] - 2026-12-12

### Added

- ListenBrainz top releases and listening activity reads, with profile privacy, UTC calendar ranges and the shared read budget; documented legacy route equivalents and local snapshot limitations (ISSUE-347).

## [0.0.195] - 2026-12-12

### Added

- A track merge can be undone from the Merge task of either track, for 30 days, without typing IDs (ISSUE-346).

## [0.0.194] - 2026-12-12

### Added

- Key-based statistics and history are available at `/apis/tunetrail/v1/stats` and `/apis/tunetrail/v1/listens`, preserving authentication, parameters, response formats and transport (ISSUE-342).

### Removed

- **Breaking:** `GET` and `OPTIONS /apis/web/v1/stats` and slugless `GET /apis/web/v1/listens` now return 404 without redirects. Stop multi-scrobbler before updating, switch its `koito` client to `listenbrainz` with URL `…/apis/listenbrainz/` and the key owner's profile slug as `username`, then restart it. Update Homepage, Glance and script URLs. Scrobblet, browser history pages and Koito file imports are unchanged. This move uses a single-release notice (ISSUE-342).

## [0.0.193] - 2026-12-12

### Fixed

- History reads preserve submitted listen durations, including tracks without an album, and use them for derived recording MSIDs (ISSUE-344).

## [0.0.192] - 2026-12-12

### Changed

- Key-based dashboard statistics now use ListenBrainz-style JSON errors, CORS and advisory rate headers while preserving existing clients; the stable reading contract and Homepage/Glance examples are documented (ISSUE-339).

## [0.0.191] - 2026-12-11

### Added

- ListenBrainz history reads support exclusive timestamp pagination and derived recording MSIDs for public profiles and private profiles with their own key (ISSUE-338).

## [0.0.190] - 2026-12-11

### Added

- ListenBrainz playing-now reads expose ephemeral playback for public profiles and private profiles with their own key (ISSUE-337).

## [0.0.189] - 2026-12-11

### Changed

- ListenBrainz clients now receive compatible token-query validation, request limits, JSON errors, CORS, pagination and dated-history rankings, while private profiles still require their own key (ISSUE-321).
- Playing-now submissions can return stable, calculated recording MSIDs without storing listening history (ISSUE-321).

## [0.0.188] - 2026-12-11

### Changed

- Metadata review keeps artist labels and consolidated dates, shows missing values and sources, and offers service searches in a stable, responsive dialog (ISSUE-336).

## [0.0.187] - 2026-12-11

### Fixed

- The Activity "Streak" now shows the longest run of consecutive listening days in the grid window instead of the current streak, which read zero after a quiet day (ISSUE-334).

## [0.0.186] - 2026-12-11

### Changed

- The health center now groups history quality, reviews, metadata and deliveries into four tabs, with metadata review available from receipt and review lists (ISSUE-324).

## [0.0.185] - 2026-12-11

- No user-visible changes (ISSUE-323).

## [0.0.184] - 2026-12-10

- No user-visible changes (ISSUE-322).

## [0.0.183] - 2026-12-10

### Added

- The ingestion health page now shows a per-profile history quality report: listens without a measured or catalog duration, suspicious receipt times, repeated submissions and ingestion gaps, each explained in plain language (ISSUE-097).

## [0.0.182] - 2026-12-10

### Fixed

- Slugless history and statistics reads now use the player API key to select its profile, allowing multi-scrobbler’s `koito` client to work with multiple or private profiles (ISSUE-317).

## [0.0.181] - 2026-12-10

### Added

- Opening the page of an artist or album without an image now looks it up in the background; it shows on the next load (ISSUE-307).
- Added `TUNETRAIL_BACKFILL_MEDIA_ON_STARTUP`; set it to `false` to skip the startup search for missing images and durations (ISSUE-307).

### Changed

- Each start now looks up at most 100 missing artist images, 100 album images and 100 track durations instead of the whole library, beginning at a random point so every pending item gets its turn (ISSUE-307).

## [0.0.180] - 2026-12-10

### Added

- Import selected ListenBrainz listens with resumable background processing, automatic progress without JavaScript, completion/finalization controls and fresh history reads; recognize existing legacy listens across artist credit separators (ISSUE-087).
- Preserve declared ListenBrainz service and sender evidence in ingestion receipts, with credential-free bounded origin URLs and compatible retries (ISSUE-087).
- Reconcile ListenBrainz history from account settings with a preview, remembered exclusions and idempotent import using the profile relay token (ISSUE-087).

## [0.0.179] - 2026-12-10

### Fixed

- The container no longer shows as unhealthy when `TUNETRAIL_LISTEN_PORT` or `TUNETRAIL_BIND_ADDR` changes where the server listens (ISSUE-320).

## [0.0.178] - 2026-12-10

### Security

- Updated Go to 1.26.12 and the `chi`, `x/net`, `x/crypto`, `x/text` and `x/image` libraries to fix known vulnerabilities (ISSUE-319).

## [0.0.177] - 2026-12-10

### Added

- The unfiltered listening history now groups listens into sessions, split by pauses of more than 30 minutes, with the time span, track count and duration (ISSUE-095).

## [0.0.176] - 2026-12-10

### Added

- Added a guide to sending plays with external collectors such as multi-scrobbler and Scrobblet, and what to use for Deezer and TIDAL (ISSUE-085).

## [0.0.175] - 2026-12-10

- Simplify server configuration into seven tabs with General first, a single source-order selector, collapsible limits and details, and restart-based structured logging via `logging.structured` (ISSUE-314).

## [0.0.174] - 2026-12-10

### Fixed

- Saving the home page or a profile to the home screen on iPhone or Android now uses the TuneTrail icon, and the shortcut opens the saved address (ISSUE-076).

## [0.0.173] - 2026-12-10

### Changed

- The Interest over time chart on artist, album and track pages draws continuous rises and falls as smooth curves instead of a series of steps, still without going past the plotted values (ISSUE-077).

## [0.0.172] - 2026-12-09

### Added

- The rewind has a Share link to download image cards of the month (Top 5, most played) and of the year, in feed and stories sizes, with the profile name hidden unless you ask for it (ISSUE-099).

## [0.0.171] - 2026-12-09

### Added

- "Now Playing" on the home and on artist, album and track pages updates by itself while the tab is visible, without reloading the page (ISSUE-084).

## [0.0.170] - 2026-12-09

### Changed

- An invalid `TUNETRAIL_ARTIST_SEPARATORS_REGEX` no longer stops the server from starting: empty or invalid patterns, and patterns that match empty text, are ignored with a startup warning, and the default separator applies if none remain (ISSUE-295).

## [0.0.169] - 2026-12-09

### Added

- Eleven new appearance themes inspired by color gradients: Horizon and Sorbet (Horizon also in a dark variant), Aurora, Blossom, Opal, Synthwave, Afterglow, Ember, Supernova and Riviera (ISSUE-306)

### Removed

- The Catppuccin Macchiato and Gruvbox Light themes; Gruvbox Dark is now simply Gruvbox, and browsers that had a removed or renamed theme selected fall back to the default (ISSUE-306)

## [0.0.168] - 2026-12-09

### Changed

- Spotify, Last.fm and Maloja JSON imports now stream the file one item at a time instead of loading it whole, so large histories (above the former 32 MiB and 500,000-token limits, up to 512 MiB and 250,000 entries) are accepted with constant memory; a file with invalid JSON or an unreadable Spotify timestamp is still refused before anything is saved, and re-importing a file imported earlier is still recognized as a duplicate (ISSUE-298).

## [0.0.167] - 2026-12-09

- Quick Facts now show compact tooltips matched to every period, rounded badges, a clearer most-active-day date, and adaptive all-time strips (ISSUE-300).

## [0.0.166] - 2026-12-09

### Changed

- Imports now report why rows were skipped (not a completed play, missing artist or title, unreadable date, outside the import window, invalid JSON, oversized); the manual import folder returns these counters, startup imports log one summary line per file, and a file in which no row could be admitted (for example a Spotify export in the wrong format) is rejected with a clear reason and moved to `import_failed` instead of being reported as a success. Re-importing a file that is entirely duplicated is still a success, and the manual import folder now answers 200 with the counters instead of 204 (ISSUE-297).

## [0.0.165] - 2026-12-08

### Added

- Administrators can read, filter and download recent server logs at **Administration → Logs**, turn on debug details for 30 minutes without restarting, and see recent errors and warnings on the health page; logs stay in memory only, with space reserved for recent warnings and errors, and are lost on restart (ISSUE-294).

## [0.0.164] - 2026-12-08

### Changed

- `tunetrail reset-password <username>` now resets only the named account and revokes its sessions; calling it without an argument now fails (ISSUE-293).

## [0.0.163] - 2026-12-08

### Changed

- Every log line now carries the minimum structured fields (`type`, `component`, and `profile`/`request_id` when applicable), including lines written through the standard library log (migrations, server errors); song, album and artist titles are logged only at debug level, and `reset-password` prints the new password to the command output instead of the log (ISSUE-112).

## [0.0.162] - 2026-12-08

- Visitors can read the original release notes after an update or from About, with server-configurable automatic opening and reading colors suited to their theme (ISSUE-289).

## [0.0.161] - 2026-12-08

### Fixed

- Artist photos from Navidrome/Subsonic and Last.fm are used only when the artist name matches (ignoring case), Deezer's blank silhouette is no longer saved as a photo, and Deezer now tries an artist's other names; images already saved are not changed (ISSUE-292).

## [0.0.160] - 2026-12-08

### Added

- A profile's artist and album covers can be downloaded as a ZIP of any size, restored into another installation only by copying it to the server's import folder; covers already there are kept (ISSUE-103).

### Changed

- History exports now use format version 3, which also carries genres, tags, dates, artist country, ISRC and BPM; versions 1 and 2 still import, and `?version=2` serves earlier releases (ISSUE-103).
- Importing an archive now downloads each new item's cover from the address recorded in the file instead of searching for another one (ISSUE-103).

### Security

- Exported histories no longer include Navidrome cover addresses, which carried the access parameters of the account; treat files exported earlier as secret (ISSUE-103).

## [0.0.159] - 2026-12-08

- Home and Rewind show a server-rendered listening fingerprint with accessible values and elapsed-day consistency; Home cards align side by side, and one-day periods hide the fingerprint (ISSUE-262).

## [0.0.158] - 2026-12-08

- Player API keys can now read their own profile’s statistics, including private profiles, through ListenBrainz-compatible count, artist and track endpoints; key screens explain this access (ISSUE-287).

## [0.0.157] - 2026-12-07

- Album covers from Navidrome (Subsonic) are now used only when the album matches by MusicBrainz release ID or by title and artist, so a same-titled album no longer lends its cover; otherwise the other cover sources are tried. Covers already saved are not changed (ISSUE-288).

## [0.0.156] - 2026-12-07

- In the recent plays table, the cover now takes only its own width, leaving the rest of the row to the track title (ISSUE-249).
- History and rankings now center the period menu, the selected interval and the filters; in rankings, Filters sits beside the interval (ISSUE-249).
- In Brazilian Portuguese, history and rankings now show the selected period in Portuguese instead of "All Time" and English month names (ISSUE-249).

## [0.0.155] - 2026-12-07

- The image page used without JavaScript now lays out the artwork upload in the same single column as the dialog, with a Cancel button that returns to the item and no drag hint, which cannot work there (ISSUE-152).

## [0.0.154] - 2026-12-07

- Deezer album cover searches now require matching album and artist names to avoid covers from another artist with the same album title (ISSUE-281).

## [0.0.153] - 2026-12-07

- Monthly and yearly Rewind add a Discoveries section with first-listen proportions and the most played discovery of each kind, with its cover, keep categories visible without albums, and exclude undated events consistently (ISSUE-261).

## [0.0.152] - 2026-12-07

- No user-visible changes (ISSUE-149).

## [0.0.151] - 2026-12-07

- The Brazilian Portuguese interface now uses "reprodução" / "reproduções" for listening records instead of mixing in "escuta" / "escutas", and says "Ouvindo desde" for the listening-since caption (ISSUE-151).

## [0.0.150] - 2026-12-07

- Listens before January 1, 1971 UTC remain in history and totals but no longer affect calendar statistics; Health shows their count when there are any (ISSUE-282).

## [0.0.149] - 2026-12-07

- The per-profile deletion dialog disables the delete button and says there is nothing to remove when the item has no listens in that profile; a forged submission still deletes nothing on the server (ISSUE-148).

## [0.0.148] - 2026-12-07

- Artist, album and track rankings, and the Home track list, show whether each item moved up, moved down, kept its position or is new compared with the previous period. While a calendar year, month or week is still running, its ranking range now ends at the current moment instead of the end of the period (ISSUE-093).

## [0.0.147] - 2026-12-07

- Server configuration fields show their conf.toml key inside the collapsed details of each field, so someone editing the file by hand finds the right key (ISSUE-200).

## [0.0.146] - 2026-12-07

- Rewind year list: uppercase Years heading aligned with the monthly year, equal-size year boxes, and a partial-clock mark (◔) instead of "So far" for the year in progress (ISSUE-284).

## [0.0.145] - 2026-12-06

- Annual Rewind includes the current year from December 1 in your timezone, marked as in progress (ISSUE-284).

## [0.0.144] - 2026-12-06

- Home and Rewind reuse historical statistics and avoid repeated history scans for faster loading (ISSUE-177).

## [0.0.143] - 2026-12-06

- Versions now use SemVer 0.0.N while continuing the existing release sequence; 0.142 continues as 0.0.143 (ISSUE-279).

- Deployment now requires TUNETRAIL_* variables only; rename the seven keys in an existing deploy/.env once, preserving their values (see DEPLOYMENT.md); direct application configuration keeps legacy aliases with warnings until 2.0 (ISSUE-279).

## [0.142] - 2026-12-06

- Site search now lists tracks without an album and matches any part of a track title, prioritizing exact titles, prefixes and partial matches with case-insensitive accented titles and similarity ranking within each group (ISSUE-244).

- Track merge search includes tracks without an album, labeled Unknown release, with reviewed MusicBrainz ID cleanup and undo in either direction (ISSUE-244).

## [0.141] - 2026-12-06

- A new listen whose artist, album or track differs from an existing entry only by letter case (Unicode-aware, accents kept) joins that entry when it is the only match and no MusicBrainz ID contradicts it; several matches go to identity review. The catalog keeps its first spelling and the receipt records `case_fold_match` with rule `casefold-v1` (ISSUE-136).

## [0.140] - 2026-12-06

- Correct or clear the MusicBrainz ID of a track without an album, separate it from a recording shared by different tracks without losing listens, or review a merge when the corrected ID belongs to another recording; each change asks the metadata sources again. A release that confirms an ID no longer validates different tracks that only declared it: they move to their own recording, while merged tracks stay. A listen without an album that repeats an ID already used elsewhere, or that an administrator corrected, joins the existing track with the same title and artists; an ID new to the catalog still creates its own recording. Metadata lookups use the catalog's recording ID before the one a listen declared (ISSUE-243).

## [0.139] - 2026-12-06

### Added

- Health Inbox shows declared clients, versions and players, marks missing or partial origins, and filters receipts by client/player. (ISSUE-192)

## [0.138] - 2026-12-04

- Resending a listen with the same trusted external ID is now dropped as a silent duplicate even with duplicate review on, instead of opening a pending review (ISSUE-229).

## [0.137] - 2026-12-03

- No user-visible changes (ISSUE-169).

## [0.136] - 2026-12-03

- No user-visible changes (ISSUE-086).

## [0.135] - 2026-12-03

- Add accessible mini bar charts for listening time and play distribution in the home Quick Facts cards (ISSUE-167).

## [0.134] - 2026-12-03

### Added

- Metadata rules can use a regular expression, to remove text that varies such as `- Remastered 2011` or `(Super Deluxe Edition)` from new player listens; the guide shows ready-made rules for remaster and deluxe editions. Past listens keep their text. The upgrade rebuilds the rules table (schema version 5) and keeps every rule (ISSUE-137)

## [0.133] - 2026-12-03

- Improve home facts with listening time, daily average and busiest date, in compact Quick Facts cards with previous-period values and colored change labels (ISSUE-260).

## [0.132] - 2026-12-03

### Changed

- The theme panel no longer offers navigation labels: the side navigation always shows icons only, with tooltips on desktop (ISSUE-272)

## [0.131] - 2026-12-03

- Rewind has a narrower centered layout, clearer period headings, capitalized Portuguese month labels, and grouped statistics without the date-time range (ISSUE-271).

## [0.130] - 2026-12-03

### Changed

- Metadata rules are now server-wide: administrators manage them in Server configuration → Metadata rules, and they apply to new player listens of every profile. The Rules tab left My account; on upgrade, existing per-profile rules are merged and only rules an administrator had turned on stay on (ISSUE-270)

## [0.129] - 2026-12-03

- History export now freezes its snapshot from the exporting profile's own listens, so the listens of other profiles no longer set a profile's export boundary (ISSUE-274).

## [0.128] - 2026-12-03

### Changed

- New installations create the administrator `default` (password `changeme`) with the profile `/default`; an invalid `TUNETRAIL_DEFAULT_USERNAME` or `TUNETRAIL_DEFAULT_PASSWORD` stops the first startup with a clear message (ISSUE-275)

### Added

- The Account page and the startup log warn while the administrator keeps the default password (ISSUE-275)

## [0.127] - 2026-12-03

### Added

- Eleven new appearance themes inspired by popular terminal palettes: Dracula, Nord, Nord Snow, Catppuccin Latte and Macchiato, Gotham, Gotham Day, Gruvbox Dark and Light, Tokyo Night and Tokyo Night Day (ISSUE-278)

## [0.126] - 2026-12-03

- Removed unused legacy API-key lookups that ignored the profile, so keys can only be read, renamed, or deleted within their own profile (ISSUE-273).

## [0.125] - 2026-12-03

- Account, Health center, and Server configuration menus now share the underlined ranking tabs (ISSUE-266).

## [0.124] - 2026-12-03

- No user-visible changes (ISSUE-276).

## [0.123] - 2026-12-02

### Added

- Profile owners can edit music metadata with manual values that take precedence on media pages, charts and rankings (ISSUE-248)

## [0.122] - 2026-12-02

### Changed

- My account joins the Account and Profile tabs into one, where the username is also the profile address, so changing one changes both, the name accepts any text and a password change asks for the current password (ISSUE-269).

## [0.121] - 2026-12-02

### Changed

- The profile relay needs no approval and shows the token with Test, Save, Turn off and Delete buttons, while HTTP, private, loopback and link-local destinations follow only the two global relay options (ISSUE-268).

## [0.120] - 2026-12-02

- No user-visible changes (ISSUE-228).

## [0.119] - 2026-12-02

### Changed

- Changing an account's role revokes its pending activation or recovery token and signs the account out of every open session (ISSUE-227).

## [0.118] - 2026-12-02

### Changed

- The sidebar profile icon opens the full profile list and the header avatar always opens the listening-profile picker, signed in or not, while My account stays in the More menu (ISSUE-267).

## [0.117] - 2026-12-02

### Changed

- Rankings use underlined tabs, collapsible filters, a first-place highlight and responsive result columns (ISSUE-264).

## [0.116] - 2026-12-02

### Fixed

- TuneTrail archives of 250,000 listens or more now import completely through the web upload and the import folder, which previously refused them near a few thousand listens (ISSUE-245).

## [0.115] - 2026-12-02

### Changed

- Navidrome matching accepts safe artist credit, accent and whitespace differences and reports lookup rejection reasons (ISSUE-265).

- Health counts only items without identity or metadata at any level and separates partial answers and provider failures (ISSUE-265).

### Added

- Review metadata with grouped, prefilled inputs and ordered genre/tag lists, and save only edited manual fields from Health, including without JavaScript (ISSUE-265).

## [0.114] - 2026-12-01

### Added

- Listening history is enriched automatically with resumable processing, provider request limits, priority for new listens, and progress monitoring in the Health center (ISSUE-213)

## [0.113] - 2026-12-01

### Added

- View music metadata and listening hours, with genre, decade and country charts and rankings, with bars colored by tied ranking position, top albums per decade and local country flags, when enrichment is enabled (ISSUE-212).

## [0.112] - 2026-11-30

### Changed

- Server configuration is organized into separate sections with clearer MusicBrainz settings (ISSUE-259).

## [0.111] - 2026-11-30

### Fixed

- Image errors, such as a busy server right after an import, are no longer cached for 30 days by browsers and proxies; copies already stored stay until that cache is cleared (ISSUE-258).

## [0.110] - 2026-11-29

### Fixed

- Playing-now forwarding now respects relay approval, pauses, and network permissions (ISSUE-256).

## [0.109] - 2026-11-29

### Removed

- The `ENABLE_LBZ_RELAY`, `LBZ_RELAY_URL` and `LBZ_RELAY_TOKEN` environment variables, with either prefix, no longer configure a relay: the server ignores them and warns at startup. Configure the relay on the profile in the administration and allow the destination there; saved relays keep working (ISSUE-255).

## [0.108] - 2026-11-29

### Fixed

- Restoring a TuneTrail archive over a profile that already has some of its listens no longer saves them again: listens at the same time with the same track and artists are counted as duplicates, and matching tracks, albums and artists are reused (ISSUE-252).
- A TuneTrail archive restore no longer fails when a new track carries a MusicBrainz track ID that another track already uses (ISSUE-252).
- Three historical notes in the deployment guide show their original version numbers again, and publishing a release no longer rewrites them (ISSUE-250).

## [0.107] - 2026-11-29

### Changed

- A Koito database (schema 2) now upgrades to the current schema in a single step, in about half the time and with less temporary disk space (ISSUE-195).

### Removed

- Databases written by earlier TuneTrail versions (schema 3 to 33) no longer open: the server leaves them unchanged and asks you to export each profile as JSON with the version you used before and import it into a new database (ISSUE-195).

## [0.106] - 2026-11-29

### Fixed

- Text contrast, focus indicators and heading levels now meet WCAG 2.2 AA across the public and account pages; muted text in the Midnight, Rosebud, Pearl, Catppuccin and Urim themes and error text in Pearl and Rosebud reach the required contrast, keyboard focus is no longer hidden behind the fixed navigation, period or save bars, the listening history table announces its columns, and the home dashboard exposes its profile as the page heading (ISSUE-078).

## [0.105] - 2026-11-28

### Fixed

- New album-only metadata from Navidrome is restored when a deleted listen is played again (ISSUE-240).

## [0.104] - 2026-11-28

- No user-visible changes (ISSUE-208).

## [0.103] - 2026-11-28

- No user-visible changes (ISSUE-207).

## [0.102] - 2026-11-28

- No user-visible changes (ISSUE-237).

## [0.101] - 2026-11-28

### Changed

- Empty identification answers are retained per profile and source and can be reconsulted from ingestion health; earlier versions cannot open the upgraded database (ISSUE-239).

## [0.100] - 2026-11-28

### Added

- Each profile owner can set literal metadata rules (replace an exact value, or remove a prefix or suffix, in title, artist or album) with a preview, applied to new listens sent by players; earlier versions cannot open the upgraded database (ISSUE-193).

## [0.99] - 2026-11-28

### Fixed

- Daily averages now divide the selected period's listens by its civil days, counting days without listens and capping in-progress periods at the query instant; /stats and /summary return the same average for the same period, and public pages no longer display the query timezone (ISSUE-176).

## [0.98] - 2026-11-28

### Changed

- Upgrading rewrites the listening history table after the usual backup, saving about 80 bytes per listen; it needs temporary free disk space, the database file does not shrink by itself, and earlier versions cannot open the upgraded database (ISSUE-206).

## [0.97] - 2026-11-28

- Configure metadata enrichment sources, their order, limits and connection tests in server settings (ISSUE-220).

## [0.96] - 2026-11-28

### Changed

- Upgrading moves each profile relay into a single database table after the usual backup, keeping its address, token, approval and queued deliveries; earlier versions cannot open the upgraded database (ISSUE-205).

## [0.95] - 2026-11-28

### Fixed

- The first-activity API now answers 200 with a null time for a profile without listens instead of a 500 error (ISSUE-233).

## [0.94] - 2026-11-28

- Listens without an album now create unknown artists, resolve exact credits after artist merges, and let catalog managers link unresolved credits (ISSUE-242).

## [0.93] - 2026-11-28

- MusicBrainz mirror URLs with embedded credentials are now rejected, enrichment records only a credential-free instance hash, and startup replaces instances recorded with the raw URL; backups made before this version keep the old text (ISSUE-226).

## [0.92] - 2026-11-28

### Changed

- Each accepted listen now takes about 300 bytes less in a new database; upgrading rewrites the ingestion receipts after the usual backup, needs temporary free disk space and cannot be opened by earlier versions (ISSUE-204).

## [0.91] - 2026-11-28

- No user-visible changes (ISSUE-247).

## [0.90] - 2026-11-28

- The now-playing API now reports the estimated playback start, preserves it for repeated track notifications, and expires playback from that start (ISSUE-189).

## [0.89] - 2026-11-28

### Changed

- Upgrading the database removes unused structures and discards ingestion receipts left by pre-release versions, keeping the listening history; it needs temporary free disk space and cannot be opened by earlier versions (ISSUE-203).

## [0.88] - 2026-11-28

- The Health center lists the tracks, releases and artists whose enrichment sources answered without data, and can reconsult them to delete those answers and queue a new lookup (ISSUE-238).

## [0.87] - 2026-11-28

- Listens without an album now count for linked artists in rankings, statistics and history, and show unlinked artist names without links (ISSUE-241).

## [0.86] - 2026-11-28

- No user-visible changes (ISSUE-187).

## [0.85] - 2026-11-28

- The removed TUNETRAIL_LOGIN_GATE setting is now ignored with a one-time startup warning; listening-history protection remains per profile (ISSUE-197).

## [0.84] - 2026-11-28

- MusicBrainz can enrich identified recordings, releases and artists with genres, tags, dates and country, while avoiding repeated empty lookups (ISSUE-217).

## [0.83] - 2026-11-27

- Page tabs no longer carry the Koito brand: the home tab shows the profile name and the other tabs show their translated page names (ISSUE-166).

## [0.82] - 2026-11-27

- Configured Navidrome libraries can enrich tracks with genres, dates, ISRCs and BPM, and use ISRCs to find MusicBrainz recordings (ISSUE-218).

## [0.81] - 2026-11-27

- No user-visible changes (ISSUE-231).

## [0.80] - 2026-11-27

- No user-visible changes (ISSUE-230).

## [0.79] - 2026-11-27

- Profiles can fill missing MusicBrainz IDs by search, unless MusicBrainz is disabled (ISSUE-216).

## [0.78] - 2026-11-26

- No user-visible changes (ISSUE-215).

## [0.77] - 2026-11-26

- No user-visible changes (ISSUE-214).

## [0.76] - 2026-11-24

- Profiles with approved forwarding to ListenBrainz can fill in missing recording and artist MusicBrainz IDs after the local catalog and Subsonic checks (ISSUE-175).

## [0.75] - 2026-11-24

- Missing recording and artist MusicBrainz IDs can now be obtained from the configured Subsonic library without delaying listens (ISSUE-174).

## [0.74] - 2026-11-23

- Listening statistics and Rewind now use the playback time reported by ListenBrainz and Spotify when available, and TuneTrail exports preserve it. A playback time of zero is treated as unknown and counts the whole track (ISSUE-190).

## [0.73] - 2026-11-23

- Added an operations guide for sharing a TuneTrail server, recovering account access, protecting listens, and upgrading or restoring a Koito SQLite database (ISSUE-164).

## [0.72] - 2026-11-23

- The avatar has a background color chosen from a list of twelve (black first) in the Profile tab. The initials and the icon turn light or dark by themselves to stay readable, a photo still covers the background, and the color is saved per profile. This adds schema 22 (a nullable column), and the upgrade makes the usual backup first (ISSUE-202).

## [0.71] - 2026-11-23

- API key details and ingestion health shortcuts have larger touch targets, key revocation is visually separated, and account and ingestion health controls show a distinct pressed state (ISSUE-074).

- Administration uses more of the available screen, unpaired cards fill their row, and expanded API keys wrap independently of their Copy button (ISSUE-074).

## [0.70] - 2026-11-23

- Fixed: with JavaScript on, the card forms of the account pages (avatar, profile name, API keys, relay, username and password) and the media management forms sent their changes to the page URL, got a 405 and reloaded without saving. They now save again, and the relay Save, Test and Remove buttons keep their own destinations (ISSUE-201).

## [0.69] - 2026-11-23

- Server configuration is now organised in cards by area (General and log, Time, MusicBrainz, Images, Subsonic, Network and relay). Each field shows where its value comes from on one line, with the saved, effective and running values one tap away; a card announces when it needs a restart, fields set by the environment are marked Locked, and Save and Test stay reachable in a bar at the bottom. Its buttons now change colour on hover and press like the account pages, and the notice about legacy and shadow forwarding was removed because those modes no longer exist (ISSUE-127).

- Server configuration can generate the Navidrome (Subsonic) parameters: a dialog takes the Navidrome username and password, calculates the token in the browser and fills the parameters field, with a connection test in the same dialog. The password is never saved or sent to TuneTrail (ISSUE-127).

## [0.68] - 2026-11-22

- Changing the language on the sign-in card keeps you there with your destination, error text uses a higher-contrast tone in the Pearl theme, and checkbox rows in confirmations are 44 px touch targets (ISSUE-128).
- Catalog reviews, account deletion reviews and the "delete listens" confirmation are now cards: an impact summary, the list of what will change, and the confirmation alone in a Danger zone, in the page and in the dialog; who can open each one is unchanged (ISSUE-128).
- Errors, warnings and success messages share one component across sign-in, redemption, account tabs, server settings and the manage pages: same look in the Yuu and Pearl themes, alerts for errors, status for the rest, and fields point to their error (ISSUE-128).
- Sign-in has one address for every role, `/login`, shown as a centred card; "Sign in" links point to it, `/admin` keeps working, and `login` is now a reserved profile URL name (ISSUE-128).
- Sign in required, access denied and page unavailable use one neutral card with fixed messages and the links of your own session; a hidden profile and a missing one look the same (ISSUE-128).
- After changing your password the sign-in form now says "Password changed. Sign in with your new password.", and a protected page opened without a session says "Sign in to continue." (ISSUE-128).

## [0.67] - 2026-11-22

- No user-visible changes (ISSUE-194).

## [0.66] - 2026-11-22

- No user-visible changes (ISSUE-196).

## [0.65] - 2026-11-22

- Occurrence ingestion now handles listening history for every profile. Duplicate review is enabled by default, and schema 21 removes the old activation flags (ISSUE-172).

- Saving a relay creates a draft. Only listens received after network approval are eligible for delivery (ISSUE-172).

- File imports use occurrence ingestion, report oversized items individually, and preserve declared MusicBrainz IDs without overwriting existing IDs (ISSUE-172).

- Occurrence file imports trim oversized optional metadata at UTF-8 boundaries and report truncated fields (ISSUE-172).

- Koito v1 occurrence imports keep listens with large alias lists and report aliases skipped at the per-item limit (ISSUE-172).

- Occurrence ingestion links known artist MusicBrainz IDs to their existing artist and holds ambiguous IDs for review (ISSUE-172).

- Koito v1 imports through occurrence ingestion preserve explicit secondary aliases and count conflicting aliases they skip (ISSUE-172).

## [0.64] - 2026-11-22

- "My account" is now the single place to manage your account and profile, with five tabs: Account, Profile, API keys, History and Relay. The Profile tab keeps the name, URL name, listen protection (with the relay note) and avatar; the separate "My profile" menu entry is gone, and the own profile has one address, `/account/profile`, so `/admin?profile=<own id>` and its `section=` variants redirect there (ISSUE-126).
- Administrators get an Administration list of accounts and profiles with a Create account and profile card. Opening another account shows the same tabs in a context banner ("Maria (@maria) · you are operating as administrator", with a Back button); its Account tab holds the root tools (recovery token, role, deletion review), which ordinary users never receive (ISSUE-126).
- With JavaScript, saving the profile, avatar, API keys, the relay and the administrator role updates only the affected card; without it every form posts and returns to the same tab. Ingestion health stays in the main menu (ISSUE-126).

## [0.63] - 2026-11-22

- The account page moves to `/account` and opens for every signed-in user, not only administrators. It has Identity, Password and Session cards, warns before a password change that every session ends, and keeps `/admin?section=account` working by redirecting to it (ISSUE-125).
- "My account" in the menu and the post-login destination of ordinary users point to `/account`; `account` is now a reserved profile slug (ISSUE-125).
- Redeeming an account token now lists the password rules before sending, asks to confirm the password, and ends at the sign-in form with a "Password set" message. A stale or foreign form (expired page, another tab) shows "This page expired or was opened in another tab. Try again." with a fresh form instead of a permission error (ISSUE-125).
- Redeeming an account token no longer fails in a real browser: the page asked for `Referrer-Policy: no-referrer`, under which browsers send `Origin: null` on the form POST and the same-origin check refused it with a permission message. The redemption page now uses `same-origin`, and a refused origin on the sign-in or redemption form shows the expired-page text with a fresh form (ISSUE-125).
- Account cards and the redemption form reuse the shared colours, hover, pressed, focus and disabled states of the rest of the app in the Yuu and Pearl themes (ISSUE-125).
- The token redemption page opens with a notice that redemption needs a browser without an open account, with links to Sign out… and All profiles; when a session is open it names the signed-in user and asks to sign out first (ISSUE-125).
- The avatar Icon field when creating or editing a profile is now a dropdown with Music, Headphones, Disc, Radio, User and Initials (no icon); the current icon is preselected (ISSUE-125).

## [0.62] - 2026-11-22

- Ingestion health shows linked counts for open items in the selected profile and adds icons to the Inbox and Outbox headings (ISSUE-188).

## [0.61] - 2026-11-22

- Occurrence ingestion accepts listens without an album and counts them under Unknown release in track rankings grouped by release (ISSUE-186).
- Listens without an album retain the submitted artist credit when an alias matches multiple artists (ISSUE-186).

## [0.60] - 2026-11-22

- Profile owners and root can discard receipts without a listen in Ingestion health, individually or all at once with a single confirmation. Each discard leaves a minimal audit entry with 90-day retention (ISSUE-185).

## [0.59] - 2026-11-22

- Ingestion health separates incoming receipts from relay deliveries and shows receipt counts and missing metadata by API key, client, and time window (ISSUE-184).

## [0.58] - 2026-11-22

- Ingestion Health lets profile owners and root reprocess all parked receipts for a profile and logs each reprocessing with the account ID and time. Resolution attempts have a 100-second deadline, and receipts parked after exhausting their claim budget get five more claims when reprocessed (ISSUE-182).

## [0.57] - 2026-11-21

- Profile owners and root can turn on duplicate review in Ingestion health, inspect evidence, and decide individually or in batches. The revision records the deciding account. With review off, indistinguishable same-second repeats count once. Distinct trusted event IDs and distinct rows in a file remain separate in either mode. With review on, an exact trusted-ID replay of a resolved non-file submission can be reviewed (ISSUE-181).
- Ingestion health keeps rarely used sources in its last-submission list and paginates the source summary (ISSUE-181).

## [0.56] - 2026-11-21

- Track merges join only the recording identity and preserve both tracks, their releases and every listen. Administrators can undo a track merge for 30 days. Later track merge or undo operations prune expired entries (ISSUE-183).
- Download and restore TuneTrail v2 history archives with event identity, release information and provenance, including listens without a release. Each download excludes events added after its first page (ISSUE-183).

## [0.55] - 2026-11-21

- Top tracks are grouped by recording by default and can be split by release, including listens with an unknown release (ISSUE-135).

## [0.54] - 2026-11-21

- Active ingestion retries transient failures up to five attempts. Profile owners and root can reprocess parked receipts from the responsive Ingestion health page (ISSUE-173).

## [0.53] - 2026-11-21

- ListenBrainz submissions whose artist ID appears only in `mbid_mapping` now match the existing artist by that ID instead of creating a duplicate artist, in both the legacy writer and the active resolver. IDs in `additional_info` keep priority (ISSUE-170).

## [0.52] - 2026-11-21

- Profile owners and root can inspect recent ingestion sources, deduplication decisions, and relay failures, and open a listen’s provenance from its management page (ISSUE-083).
- **Health** now appears in the menu above server configuration (with a heart-pulse icon) and the page follows the style of the media edit dialog, with responsive layout and hover states. The account links under the profile cards are spaced out and centered (ISSUE-083).

## [0.51] - 2026-11-21

- The sign-out item in the menu is now labeled “Sign out” without the ellipsis and shows the exit icon like the other items (ISSUE-180).

## [0.50] - 2026-11-21

- Artist, album and track headers use a color derived from the cover again, instead of always showing the same blue-gray fallback (ISSUE-179).

## [0.49] - 2026-11-21

- Active ListenBrainz ingestion queues accepted events for durable relay delivery in batches of up to 100. Destinations pause independently and retry transient failures using backoff and server rate-limit hints. Shutdown preserves pending deliveries and uses an approximately eight-second shutdown budget. Outside the supplied Compose setup, allow a longer container stop timeout. Delivery is at least once. A crash after remote acceptance, a failed local commit, or an ambiguous cancellation can cause re-delivery. A late 2xx from a previous URL becomes `destination_changed`; a manual retry uses the new URL. Active replays of pre-upgrade receipts do not repeat the original raw POST (ISSUE-082).
- The root Server panel saves `allow_http` and `allow_private_network` in `conf.toml`. Both defaults are off and changes apply after restart. Root can use **Allow this relay** to review and confirm the permissions needed by a saved destination, and remove existing exceptions. Advanced CIDR rules remain available through the API. Global permissions apply to every profile. Loopback and link-local require destination exceptions, and forbidden addresses always stay blocked. These controls govern durable delivery and connection tests. Legacy, shadow, and playing-now forwarding keep the previous transport (ISSUE-082).
- Relay warnings report the configured authority and a stable reason, at most once per profile and reason per minute. DNS answers, URL paths, queries, and tokens are omitted. Root receives detailed validation results. Non-root validation uses broad classes. The admin relay GET returns the canonical URL and omits the saved token (ISSUE-082).
- **Upgrade action for existing relays:** The SQLite v11-to-v12 upgrade is one-way and keeps a `.pre-relay-delivery-*.bak` backup. TuneTrail 0.48 and earlier refuse v12. Roll back by restoring the v11 backup. Eligible administrator relays get seeded permissions. Under the default policy, existing HTTP or LAN relays on non-administrator profiles stop delivering until root grants the necessary exceptions. Failed DNS at startup schedules a new attempt after 30 seconds (ISSUE-082).
- The upgrade guides explain that physical SQLite backups preserve credentials and require the same protection as the live database (ISSUE-082).

## [0.48] - 2026-11-20

- No user-visible changes (ISSUE-092).

## [0.47] - 2026-11-20

- The database upgrades from v9 to v11 and creates a `.pre-occurrence-ingest-*.bak` backup. TuneTrail 0.46 and earlier cannot open a v11 database. Stop the service for the upgrade and keep free disk space of at least three times the database size in the data and `TMPDIR` directories; about 21 seconds were needed with 300,000 receipts. Restoring the backup loses writes made after the upgrade (ISSUE-134).
- Occurrence-based ingestion can preserve separate album appearances of the same recording across ListenBrainz submissions and supported imports. It is opt-in per profile and available for testing on disposable databases. Profiles with a configured relay cannot use it until durable relay delivery is available (ISSUE-134, ISSUE-082).

## [0.46] - 2026-11-20

- Signing out now asks for confirmation and returns you to the public directory. “Sign out…” is available on the account and 403 pages (ISSUE-157).

## [0.45] - 2026-11-20

- Navigation follows account and profile permissions. Listeners can open their own account, manage their own listens, and sign out from the menu. Sign-in returns to an authorized page or the account’s default destination. Opening a new page refreshes the sign-out form’s validity (ISSUE-163).

- The profile protection form explains that a configured relay continues sending listens to the external service (ISSUE-163).

- Legacy listening links use the same unavailable page as missing profiles. The directory announces which profiles are protected to screen readers (ISSUE-163).

## [0.44] - 2026-11-20

- Active ingestion of ListenBrainz submissions and imports requires the master switch plus per-profile activation, with a preview and a shadow purge confirmed by the root administrator. The Review option stays blocked until the review queue exists (ISSUE-081).

## [0.43] - 2026-11-19

- To migrate the database from v7 to v8, stop the service in a maintenance window and reserve at least three times the database size in both the database directory and the SQLite temporary directory (TMPDIR). The upgrade creates the automatic backup `.pre-recording-identity-*.bak`. Versions 0.41 and 0.42 refuse a v8 database. Restoring the backup loses writes made after the upgrade, and deliveries already made by the relay remain at the destination (ISSUE-133).

## [0.42] - 2026-11-19

- Administrators can manage accounts and profiles together, grant the administrator role, and issue single-use activation and recovery tokens (ISSUE-162).

## [0.41] - 2026-11-19

- Deleting listens also removes the matching ingest receipts and frees their keys for re-import (ISSUE-171).

- The ListenBrainz API answers HTTP 503 when receipt storage fails, so the batch can be resent (ISSUE-171).

## [0.40] - 2026-11-19

- The public directory lists every profile, and owners and administrators can require login to view a profile's listens and covers (ISSUE-161).

## [0.39] - 2026-11-19

- Users manage their own data, keys and relay, with imports that keep profiles isolated and block image lookups on the internal network; global administration and the last active administrator stay protected (ISSUE-160).

## [0.38] - 2026-11-19

- Navigation gains smooth transitions and prefetching of public pages of the same profile; charts show per-interval details without extra JavaScript (ISSUE-075).

## [0.37] - 2026-11-18

- Regular user accounts now authenticate with individual sessions, administration stays restricted to administrators, and the access-denied page offers a way to sign out (ISSUE-159).

## [0.36] - 2026-11-18

- Profiles now have individual accounts; deleting the last administrator's profile is blocked (ISSUE-158).

## [0.35] - 2026-11-18

- Compact history on mobile, ellipsis actions, and media pages with a cover gradient and section navigation (ISSUE-073).

## [0.34] - 2026-11-18

- No user-visible changes (ISSUE-080).

## [0.33] - 2026-11-17

- Home shows period KPIs with comparison, now playing at the top and a fixed period selector, with historical totals next to the fluid heatmap, cell tooltips and variations beside the numbers ("More", "Less" or "Same") (ISSUE-072).

## [0.32] - 2026-11-17

- Administrators see the empty page of a track, album or artist without listens, also on reload, instead of a 404 error; visitors still get 404 (ISSUE-150).

## [0.31] - 2026-11-17

- Administration actions are now grouped in the (+) menu, with no second sidebar, no push/overlay option and no repeated period selector (ISSUE-156).

## [0.30] - 2026-11-17

- The Home "Last played" list is full width again and the desktop sidebar is icons-only by default, with a label option in the theme panel; the Retrospective replaces History in the bar and the (+) menu closes when clicking outside; the activity chart has the same maximum width as the interest chart and fits the window without scrollbars; names and text of the highlight cards and top tracks use the full column width without breaking words; the sign-in button in the administration bar uses the key icon; the retrospective's "Show playback time?" option is centered in the column (ISSUE-154).
## [0.29] - 2026-11-16

### Changed
- The interface loads local fonts, without Google Fonts; the retrospective aligns weights and casing with the Koito reference (ISSUE-070).

## [0.28] - 2026-11-16

- Navigation with a bottom bar on mobile, an icon sidebar on tablet, and a label choice in the theme menu with a period selector on desktop (ISSUE-071).

## [0.27] - 2026-11-16

- Fixes identification by secondary track aliases and refuses ambiguous associations or ones with conflicting MusicBrainz IDs (ISSUE-131).

- Pages now adapt with fluid typography, shared spacing, three screen breakpoints and cards that respond to their available space (ISSUE-069).

## [0.26] - 2026-11-16

- No user-visible changes (ISSUE-144).

## [0.25] - 2026-11-16

- Administrators can drag a new album or artist cover onto its image, preview it, and confirm or cancel before the existing artwork form is submitted (ISSUE-142).

## [0.24] - 2026-11-16

- Deleting a track, album or artist now removes only that profile's matching listens, after a confirmation that shows the count and cannot be undone; the shared catalog and other profiles are untouched, and tracks shared with other artists are kept when an artist is deleted (ISSUE-143).

## [0.23] - 2026-11-16

- The history × opens listen details and an irreversible-deletion confirmation; the list and counts update without reloading (ISSUE-141).

## [0.22] - 2026-11-16

- Media pages now offer administrator action icons with tooltips and themed task dialogs, live merge search, optional listen timezone, and artwork and heading updates without reloading (ISSUE-140).

## [0.21] - 2026-11-15

- Media management now has separate task pages, preserves old addresses, and returns confirmed merges to the surviving item (ISSUE-139).

## [0.20] - 2026-11-15

### Changed

- The stylesheets in `assets/css/` are now split into smaller files that the server joins into the same `ui.css`; the page looks the same, but a custom web directory set with `TUNETRAIL_WEB_DIR` must follow the new layout listed in `assets/manifest.json` (ISSUE-068).

## [0.19] - 2026-11-15

### Changed

- Media management (aliases, metadata, artists, listens, artist and merge searches) updates only the edited section, keeping scroll and focus and refreshing the heading when the primary alias changes. Without JavaScript, actions return to the edited section instead of the top of the page. Artwork uploads still reload the page (ISSUE-124).

## [0.18] - 2026-11-15

### Added

- Show search results while typing in the search dialog, up to five artists, albums and tracks with a link to all results; arrow keys, Enter and Escape work from the keyboard and screen readers hear the result count. Without JavaScript the full search page works as before (ISSUE-107).

### Fixed

- Closing a dialog opened with a keyboard shortcut no longer leaves focus on a hidden field, so the next shortcut works (ISSUE-107).

## [0.17] - 2026-11-15

### Added

- Add a second sidebar opened from the administration icon: Sign in for visitors; Account, Profiles and Server configuration for administrators; and About. It opens beside the first sidebar on wide screens, below it on phones, and stays open in administration (ISSUE-123).
- The theme panel separates colors, the sidebar layout and the language into bordered sections; the new layout option chooses whether the second sidebar pushes the content aside or opens over it, remembered per browser (ISSUE-123).

## [0.16] - 2026-11-15

### Changed

- Replace the About icon with a theme icon that opens a simple panel with the themes, the custom theme and the language, without tabs; the panel also works in administration and opens with the \ key (ISSUE-110).
- The settings icon now links to administration; account, server and About move to a second sidebar in a later version (ISSUE-110, ISSUE-123). The administrator badge stays only on the profile avatar.

## [0.15] - 2026-11-15

### Added

- Show a shield badge on the profile avatar when an administrator session is active, linking to administration; visitors never receive it (ISSUE-109).

### Changed

- Public pages learn the administrator session from the server, so listen deletion controls appear without an extra request (ISSUE-109).

## [0.14] - 2026-11-14

### Fixed

- Accept an IPv6 bind address such as `::` or `[::]` (Koito #74; ISSUE-115).
- Accept a decimal `listened_at` from ListenBrainz clients and exports, keeping whole seconds (Koito PR #373; ISSUE-115).
- Send a semantic API version in the Subsonic connection test, which LMS requires (Koito #211; ISSUE-115).
- Finish imports when the import and archive folders are on different volumes (Koito #185; ISSUE-115).

## [0.13] - 2026-11-14

### Fixed

- Show the Home top artists, albums and tracks side by side from about 1318px wide instead of only from 1536px; narrower windows keep the stacked layout (ISSUE-113).

## [0.12] - 2026-11-14

### Changed

- Cache versioned interface assets by content and restore public history navigation while revalidating administrative controls and sessions (ISSUE-106).

## [0.11] - 2026-11-14

### Changed

- Load the web interface from an external assets directory distributed with the executable; templates and static files are validated at startup and updates take effect after restart (ISSUE-066).

## [0.10] - 2026-11-14

### Added

- Configuration variables can use the TUNETRAIL_ prefix (and TUNETRAIL_*_FILE); KOITO_ names keep working with a startup warning and a DEPRECATED mark on the settings page, and different values under both names stop startup without revealing them (ISSUE-111).

### Changed

- The default data directory is `/etc/tunetrail`; installations that still mount `/etc/koito` keep using it with a log notice until 2.0, and TuneTrail refuses to start if both hold a database (ISSUE-111).
- The supplied compose project and service are renamed to `tunetrail`; stop the old `koito-sum` project before starting the new one (see DEPLOYMENT.md). A second server on the same data directory now refuses to start (ISSUE-111).
- Exports are named `tunetrail_export.json` and the import page offers the TuneTrail format; Koito exports are still accepted (ISSUE-111).
- The container image no longer presets configuration variables and the supplied compose file passes `TUNETRAIL_` names; an existing `deploy/.env` keeps working unchanged (ISSUE-111).
- The administrative session cookie is now `tunetrail_session`; administrators sign in again once after upgrading (ISSUE-111).
- TuneTrail now identifies itself as TuneTrail, with its own project contact, to MusicBrainz, Deezer, Last.fm and Subsonic servers (ISSUE-111).

## [0.9] - 2026-11-14

### Fixed

- Removing a track artist now removes its derived album participation while preserving independent and legacy album credits, without a database migration (ISSUE-049).

### Added

- Step-by-step guide to recover an interrupted or refused database migration and to roll back, in DEPLOYMENT.md (ISSUE-064).

## [0.8] - 2026-11-13

### Added

- Localize displayed dates, numbers, relative times and plural quantities in English and Brazilian Portuguese.

- Translate administrative pages, notices and accessibility labels using the external language catalogs.

- Translate public navigation, listening pages and rewind into Brazilian Portuguese using external language catalogs.

- Add browser language selection in settings and external English and Brazilian Portuguese catalogs for the profile-selection screen.

- Provide a sample TOML configuration and offline recovery and upgrade instructions.

- Add an authenticated server configuration page with saved, active and override states, plus a non-saving Subsonic connection test.

- Persist `conf.toml` changes atomically with revision tracking and comment preservation.

- Read optional `conf.toml` settings with environment and `_FILE` precedence, validation and bounded Subsonic startup checks.

- Go administration includes login/account, profiles, avatars, keys,
  relay, import/export, catalog editing and reviewed deletion/merging. Forms work
  without JavaScript, preserve profile context and reject duplicate submissions.
- Listening history links to exact-record management with filtered return, and
  the Go editor supports artist/merge search, timezone selection and artwork drop.

- Isolated Go visual preview for the interface migration, with fictional profiles,
  existing themes and cards; available through `make ui.preview` without a database.
- `KOITO_WEB_UI=go` renders profile selection, home, rankings and listening
  history from real scoped data, with search, appearance and existing admin actions.

### Changed

- Improve rewind ranking spacing and keep all items visible at every screen size.

- Refine rewind accent lines and constrain ranking details to the image height.

- Align the rewind card, year navigation and theme-colored accents with the original layout.

- Keep all rewind months visible, move period modes above the summary and apply the listening-time option immediately.

- Use “reproduções” for listening records in the Brazilian Portuguese interface.

- Disable configuration fields controlled by environment variables and show the controlling variable name.

- Show profile relay tokens as ordinary editable text and require both relay fields when saving or testing.

- Migrate legacy `koito.db` databases to `tunetrail.db` with a consistent backup, schema v2-to-v3 upgrade, and conflict protection.

- Name the built application executable `tunetrail`.

- Use the TuneTrail Go module path and update repository and container references.

- Publish the `latest` container tag alongside each versioned image.

- Update project links and the target container image for the TuneTrail repository.

- Adopt TuneTrail 0.x versioning, starting at 0.3, independently of the Koito engine version.

- Rebrand the application as TuneTrail with updated browser icons and project documentation.

- The application builds and runs without CGO or libvips, including in Docker;
  the optional race detector still requires a C compiler.

- Artwork and avatars use a Go image pipeline. JPEG, PNG and static WebP are
  supported; animated images and other formats are rejected. Existing WebP
  cache files remain readable.

- Removed the React application and its build; the Go interface and public assets
  are bundled with the server. Existing `KOITO_WEB_UI=react` must be removed.

### Fixed

- Add breathing room between dropdown arrows and the edge of selection fields.

- Prevent the listening-interest curve from overshooting its values and disappearing at the graph boundaries.

- Automatic artist and album images are protected from orphan cleanup while
  their catalog associations are being saved.

- Administrative image uploads now limit waiting requests before reading their
  bodies, and report oversized files and unsupported formats consistently.
  Concurrent requests for the same image can cancel independently.

- Go administration now uses the same responsive navigation style as public pages.
- The default VS Code debug configuration starts Go directly and opens its
  address, without waiting for the React development server.
- Administrative controls and links in the Pearl theme have more readable
  text contrast and focus outlines.
- Profile selection and personal search remain reachable from Go navigation
  when JavaScript is disabled.
- Successful ListenBrainz submissions and storage errors now send the JSON
  content type in the HTTP response headers.
- ListenBrainz submissions now reject request bodies over 16 MiB before
  buffering or forwarding them; the existing 1,000-listen limit remains.
- A failed artist-to-album association is reported instead of saving a listen
  as if the association had succeeded.
- Concurrent listens with different metadata no longer collide when names
  contain separator characters.
- Automatic image downloads and provider responses now have size and timeout
  limits, image files are published atomically, and failed downloads return a
  fallback to each requester. Provider queues cancel pending work at shutdown.
- Profile and player-key lookups report database failures as server errors
  instead of incorrectly claiming that a profile or key does not exist.
- A stale now-playing lookup or catalog confirmation no longer removes a newer
  playback update from the same profile.
- Upload imports distinguish invalid files from storage failures while warning
  that some records may already have been saved.
- Media alias and artist-relation endpoints return not found for media outside
  the selected profile, instead of reporting a server error.
- Listening activity, streaks and active days now use local calendar dates,
  including fractional offsets and daylight-saving transitions. Month and ISO
  week filters resolve in the selected timezone, and include the last second.
- Activity graphs now fill the correct default, Monday-based weekly and annual
  ranges and retain the process timezone when no timezone is supplied.

- Administrator credentials and request query parameters are no longer written
  to startup or access/search logs. Ambiguous logout cookies are rejected and
  cross-origin rejections prevent caching.
- Catalog deletion and merges no longer sweep unrelated unplayed tracks or
  artists; an unplayed merge destination is retained.
- Profile deletion distinguishes stale confirmation from database failures and
  checks image references before removing a cached avatar.

- Editing track artists uses one transaction and no longer removes unrelated
  unplayed catalog entries; missing relations cannot clear an existing primary.
- Artwork replacement keeps shared images, cleans up failed publications, and
  bounds downloads, redirects, upload size and image dimensions.
- Administrative alias edits reject removal of a primary or missing alias;
  listen deletion rejects overflowing track identifiers.

- Profile import uploads no longer enter the startup import queue, report archive
  failures, respect cancellation and enforce JSON and ZIP resource limits.
- Exports include pre-1970 listens and stop cleanly on stream errors without
  appending an error document to a partially written download.

- Profile relay validation and forwarding share bounded timeouts and responses,
  reject redirects, and retry server errors with the complete payload.
- Avatar publication is protected from concurrent orphan collection; a failed
  association lookup no longer causes that collector to delete images.

- Catalog merges reject invalid, identical or missing source/destination IDs,
  preserve transactional reads with a single SQLite connection, and return
  public errors without database details.
- Rewind and summary API averages now count the full selected calendar period,
  including leap days and daylight-saving changes. All-time averages use the
  profile’s first listen through the current date; rolling ranges use elapsed days.
- Dragging artwork onto a track editor targets the track’s album rather than the
  track ID; image handling follows the active item when switching pages.
- Version checks now read the multiuser design documents from `docs-dev/`.
- Chart filters retain their profile slug; pagination starts at one, date labels
  use the queried interval, and history refreshes after administrative deletion.
- Listening history uses a deterministic tie-break for simultaneous plays and
  propagates count-query failures instead of returning misleading totals.
- Media details propagate count, duration and rank-query failures; their API
  distinguishes missing items (404) from internal failures (500), and rejects
  nonpositive IDs (400).
- Interest intervals now match their listen counts, include the final instant,
  exclude future listens, and reject bucket counts outside 1–512 before allocating.
  Internal interest-query errors no longer expose database details in the API.

### Changed

- Administrator sessions now have fixed 24-hour or 30-day lifetimes matching
  their cookies. Changing the password revokes all sessions and requires login
  again, including logins racing with the password change.
- Go Home and the prepared media pages share activity calendars with accessible
  data tables; media interest uses server-rendered SVG and a non-JavaScript table.
  Media details, rewind and management links are served by Go.
