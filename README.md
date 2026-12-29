<div align="center">

  <img src="assets/brand/icon.png" alt="TuneTrail logo" width="180">

# TuneTrail

**Your music. Your journey.**

A self-hosted listening history.

A single Go server with HTML and minimal JavaScript: no React, no CGO, no libvips.

**[Live demo](http://tunetrail.brgr-lab.com.br/)** · **[Installation](#installation)** · **[Features](#features)** · **[Releases](https://github.com/ebrgr/tunetrail/releases)**

<a href="http://tunetrail.brgr-lab.com.br/"><img src="assets/brand/home-overview.webp" alt="TuneTrail Home page for one year: all-time stats, listening activity grid, achievements, and the top artists, albums and tracks" width="100%"></a>

</div>

TuneTrail is a self-hosted listening history. It records what you play, accepts scrobbles from any ListenBrainz-compatible player and turns them into statistics for artists, albums and tracks. 

One server can hold several listening profiles, each with its own history, keys and visibility.

It began as a fork of [Koito](https://github.com/gabehf/Koito) and has grown into a larger project (see [Origin](#origin)). Koito is a good fit if you want a lightweight server for your own listens. **TuneTrail** adds what a household or a small group needs on top of that: **separate profiles**, an **administration area**, a **wider ListenBrainz-compatible API**, a **Rewind with shareable images**, **Achievements**, **metadata rules** and an **ingestion health page**. The interface is plain server-rendered HTML with a small amount of JavaScript, so there is no Node.js, React or CGO in the build, and the Alpine-based container image is about 30 MB compressed for amd64 and arm64. SQLite keeps your data in a single local directory.

## Features

<img src="assets/brand/home-quick-facts.webp" alt="Quick Facts: listening time, average plays per day and the most active day, each compared with the previous period" width="100%">

- Listening profiles each with:
  -  Public or private, 
  - Own history, 
  - Statistics,
  - Submission keys.

- A ListenBrainz-compatible API:
  -  for submitting listens 
  - reading statistics (players, collectors and dashboards)
  - Optional relay forwards listens to another compatible server.
- A Home page with several widgets:
  -  Totals, 
  - Listening activity grid and clock, 
  - Rankings of artists,  albums, tracks, genres, decades and countries.
  -  Favorites and search are one click away.
- Rewind for any month or year, with images you can download and share.
- Achievements,
- Imports:  
  - from Koito, Last.fm, ListenBrainz, Maloja and Spotify history files, and an export of your history.

- Metadata tools: 
  - MusicBrainz enrichment, manual edits, regex rules and image sources.
- Administration area for profiles and server settings, with logs and an ingestion health page that explains how duplicate listens were handled.
- Several themes, in English and Brazilian Portuguese. Help improving the translations is welcome.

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

Next:

- [ ] Every configuration option available through `conf.toml` or the interface.
- [ ] More charts: a streamgraph of artists and genres over time, a listening-hours clock and a sessions view. Mockups are being reviewed.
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