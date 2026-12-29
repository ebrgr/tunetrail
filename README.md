<div align="center">

  <img src="assets/brand/icon.png" alt="TuneTrail logo" width="180">

# TuneTrail

**Your music. Your journey.**

A self-hosted home for your listening history.<br>
Scrobble from any ListenBrainz-compatible player and see where your music takes you.

[![Release](https://img.shields.io/github/v/release/ebrgr/tunetrail?color=c4a7f2)](https://github.com/ebrgr/tunetrail/releases)
[![Tests](https://github.com/ebrgr/tunetrail/actions/workflows/test.yml/badge.svg?branch=main)](https://github.com/ebrgr/tunetrail/actions/workflows/test.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-c4a7f2)](LICENSE)

### [Try the live demo](http://tunetrail.brgr-lab.com.br/) · [Install with Docker](#installation) · [See what's new](https://github.com/ebrgr/tunetrail/releases)

<a href="http://tunetrail.brgr-lab.com.br/"><img src="assets/brand/home-overview.webp" alt="TuneTrail Home page for one year: all-time stats, listening activity grid, achievements, and the top artists, albums and tracks" width="100%"></a>

</div>

## Why TuneTrail

- **Your history stays with you.** One Go server and one SQLite database in a single local directory.
- **Works with what you already use.** Any player that can send listens to ListenBrainz can send them to TuneTrail, and an optional relay forwards them to another compatible server.
- **Made to share.** Each person gets a listening profile with its own history, statistics and keys, public or private.
- **Light to run.** Server-rendered HTML with minimal JavaScript: no React, no Node.js, no CGO. The image is about 30 MB compressed, for amd64 and arm64.

## See your music differently

<img src="assets/brand/home-quick-facts.webp" alt="Quick Facts: listening time, average plays per day and the most active day, each compared with the previous period" width="100%">

<table>
  <tr>
    <td width="50%" valign="top">
      <img src="assets/brand/genre-flow.webp" alt="Genre flow: colored bands that show how much each genre was played, month by month" width="100%">
      <p><strong>Genre flow</strong><br>Watch your taste change, month by month.</p>
    </td>
    <td width="50%" valign="top">
      <img src="assets/brand/artist-origins.webp" alt="Origins: a tile map of the world where brighter countries have more plays" width="100%">
      <p><strong>Origins</strong><br>See which countries your artists come from.</p>
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <img src="assets/brand/achievements.webp" alt="History achievements: earned awards and the five levels for number of plays" width="100%">
      <p><strong>Achievements</strong><br>Streaks, milestones and gold albums, with the date you earned them.</p>
    </td>
    <td width="50%" valign="top">
      <img src="assets/brand/ingestion-health.webp" alt="Ingestion health: pending reviews, failures, missing metadata and history quality" width="100%">
      <p><strong>Ingestion health</strong><br>Know what arrived, what is missing and what needs your attention.</p>
    </td>
  </tr>
</table>

## Features

| Area | What you get |
| --- | --- |
| **Home and charts** | Totals, activity grid, listening clock, and rankings of artists, albums, tracks, genres, decades and countries |
| **Rewind** | Any month or year in review, with images to download and share |
| **Imports** | History files from Koito, Last.fm, ListenBrainz, Maloja and Spotify, and an export of your own history |
| **Metadata** | MusicBrainz enrichment, image sources, manual edits and regex rules |
| **API** | ListenBrainz-compatible, to submit listens and read statistics from players, collectors and dashboards |
| **Administration** | Accounts, profiles, server settings, logs and a health page that explains how duplicate listens were handled |
| **Themes and languages** | Several themes, in English and Brazilian Portuguese. Help improving the translations is welcome |

TuneTrail began as a fork of [Koito](https://github.com/gabehf/Koito) and has grown into a larger project (see [Origin](#origin)). Koito is a good fit if you want a lightweight server for your own listens. TuneTrail adds what a household or a small group needs on top of that.

## AI disclosure

TuneTrail is developed with the help of AI tools, namely Claude, CodeX and DeepSeek. They assist with writing code, tests and documentation, and with exploring ideas.

AI is a tool here, not the author. Every change is reviewed by a human before it is committed. All architecture decisions are made by people, who stay accountable for the code, the design and the direction of the project.

The project's history shows this work: more than a thousand commits, each one reviewed, tested and accepted by a human.



## Possible roadmap

Done:

- [x] Simplify the architecture to Go, HTML, CSS and minimal JavaScript, without React, CGO or libvips.
- [x] Multiple listening profiles with their own administration.
- [x] A multilingual interface (English and Brazilian Portuguese).
- [x] Images for social media posts, from Rewind.
- [x] Spotify history files, and Deezer and TIDAL plays through external collectors.
- [x] Achievements with stored dates and play certifications.
- [x] Genre flow over time, a listening-hours clock and a sessions view.

Next:

- [ ] Every configuration option available through `conf.toml` or the interface.
- [ ] A streamgraph of artists over time.
- [ ] Accent colors taken from album covers, and more share cards.
- [ ] A larger Achievements catalog.
- [ ] More ListenBrainz read endpoints, such as metadata and year in music.
- [ ] More metadata sources: Apple Music, Last.fm and Deezer.
- [ ] Detect skipped tracks.

## Installation

The image is `ghcr.io/ebrgr/tunetrail`, for Linux amd64 and arm64. Use the `latest` tag: it always points to the newest release. To upgrade, pull the image and recreate the container. The [releases page](https://github.com/ebrgr/tunetrail/releases) lists what changed in each version.

A minimal `compose.yaml`:

```yaml
services:
  tunetrail:
    image: ghcr.io/ebrgr/tunetrail:latest
    ports:
      - "127.0.0.1:4110:4110"
    environment:
      TUNETRAIL_DEFAULT_USERNAME: default
      TUNETRAIL_DEFAULT_PASSWORD: changeme
      TUNETRAIL_SKIP_IMPORT: "true"
    volumes:
      - ./tunetrail:/etc/tunetrail
    restart: unless-stopped
```

Then run `docker compose up -d` and open [http://127.0.0.1:4110](http://127.0.0.1:4110). The first administrator is the user and password you set in `TUNETRAIL_DEFAULT_USERNAME` and `TUNETRAIL_DEFAULT_PASSWORD`; without them it is `default` with the password `changeme`, so change it after the first sign-in. The `latest` tag also moves on prerelease versions, and a new image is published with each release, so back up the data directory before you upgrade.

The repository also has a ready-made setup in `deploy/` that reads its settings from `deploy/.env`:

```sh
cp deploy/.env.example deploy/.env
# Set TUNETRAIL_ADMIN_PASSWORD and TUNETRAIL_DATA_DIR, and TUNETRAIL_IMAGE_TAG=latest.
docker compose --env-file deploy/.env -f deploy/compose.yaml pull
docker compose --env-file deploy/.env -f deploy/compose.yaml up -d
```

See [DEPLOYMENT.md](DEPLOYMENT.md) for setup, upgrades and local builds. If you have an older `deploy/.env`, rename its keys to `TUNETRAIL_*` once and keep the values; the [upgrade table](DEPLOYMENT.md#update-an-existing-deployment-environment) lists them. The [profile and upgrade guide](docs/src/content/docs/guides/profiles.md) and the [player configuration](docs/src/content/docs/guides/scrobbler.md) cover the next steps. To bring in existing history, read the [importing guide](docs/src/content/docs/guides/importing.md), and set up your image sources before you import. All settings are in the [configuration reference](docs/src/content/docs/reference/configuration.md).

## Contributing

Bug reports and feature ideas are welcome as [GitHub issues](https://github.com/ebrgr/tunetrail/issues). Open tasks from the roadmap are mirrored there, so check for an existing issue first. If you plan a code change, open an issue to talk it through, then read [DEVELOPMENT.md](DEVELOPMENT.md) and run `make check` before you send anything.

## Development

See [DEVELOPMENT.md](DEVELOPMENT.md) and the [milestones](https://github.com/ebrgr/tunetrail/milestones). Accepted tasks accumulate on `main`, and `make release` groups them into one version: a new minor number for a set of features or a new patch number for fixes. `make version.check` checks synchronized versions. Version 1.0 is reserved for a later decision.

## Origin

TuneTrail started as a fork of [Koito](https://github.com/gabehf/Koito), the self-hosted scrobble server written by Gabe Farrell. Thank you, Gabe, for building Koito and releasing it under the MIT license. This project would not exist without it.

The fork has since grown into a larger project with a wider scope. It adds multiple listening profiles, an administration area, a server-rendered web interface and a much broader ListenBrainz-compatible API, so most of the code is now new. A comparison of the Go backends, made on 15 December 2026 against Koito at commit `947be87a`:


|                            | Koito  | TuneTrail |
| -------------------------- | ------: | ---------: |
| Lines of Go, with tests    | 17,033 | 134,108   |
| Lines of Go, without tests | 13,722 | 63,864    |
| Go files                   | 113    | 912       |


How much of Koito is still here:

- By content, 9,841 lines (58%) of Koito's current Go code still appear in the same file in TuneTrail. Of Koito's 113 Go files, 83 exist at the same path, 68 keep at least half of their lines, 7 are byte for byte identical and 30 no longer exist. Renamed or moved files are not counted, so these figures are a lower bound.
- By authorship (`git blame`), 10,906 lines of TuneTrail's Go (8.1%) still come from Koito. The other 123,189 (91.9%) were written for TuneTrail.
- By package, `internal` keeps 76% of Koito's lines, `imagecache` 72%, `queue` 56% and `engine`, which holds the HTTP handlers, 44%.
- The repository history carries 181 commits by Gabe Farrell and other Koito contributors, next to 948 commits by TuneTrail's author.

## Credits

See [LICENSE](LICENSE) for authorship and license details.