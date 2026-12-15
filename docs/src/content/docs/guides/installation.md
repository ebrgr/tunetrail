---
title: Installation
description: Guide on how to install TuneTrail to start tracking your listening history.
---

## Docker

Use the repository's `deploy/compose.yaml` and `deploy/.env.example`:

```sh
cp deploy/.env.example deploy/.env
# Set TUNETRAIL_ADMIN_PASSWORD and TUNETRAIL_DATA_DIR in deploy/.env.
docker compose --env-file deploy/.env -f deploy/compose.yaml config --quiet
docker compose --env-file deploy/.env -f deploy/compose.yaml up -d
```

The supplied file binds to localhost and requires `TUNETRAIL_ADMIN_PASSWORD`.
For existing deployments, rename the environment keys once before upgrading;
keep the data directory and all other values. Follow the
[deployment upgrade table](https://github.com/ebrgr/TuneTrail/blob/main/DEPLOYMENT.md#update-an-existing-deployment-environment).

You can find a full list of configuration options in the [configuration reference](/reference/configuration).

## Build from source

If you don't want to use docker, you can also build the application from source.

**Note that no support is provided when running TuneTrail built from source.**

Install Go at the version declared in `go.mod` and `make`. The Go application
builds with `CGO_ENABLED=0` and does not require libvips or a C compiler. Node.js
is only needed for interface script tests and documentation; the optional Go race
detector needs a C compiler.

Then, clone the repository and execute the build command using the included Makefile:

```sh
git clone https://github.com/ebrgr/TuneTrail.git && cd TuneTrail
make build
```

When the build is finished, you can run the executable at the root of the directory.

```sh
./tunetrail
```

Then, navigate your browser to `localhost:4110` to enter your TuneTrail instance.

## First sign-in

With the supplied Compose file, use the username and password from
`TUNETRAIL_ADMIN_USERNAME` (default `admin`) and `TUNETRAIL_ADMIN_PASSWORD`.

For a source build on a new database, the first startup creates the administrator `default` with the
password `changeme`, and its profile at `/default`. Sign in at `/login` with these
values. To use other values, set `TUNETRAIL_DEFAULT_USERNAME` and
`TUNETRAIL_DEFAULT_PASSWORD` before the first startup (see
[Configuration](/reference/configuration)).

:::caution
Change the default password in **My account → Account → Password** after the first sign-in.
Until you do, the Account tab shows a warning.
:::

## Listening profiles and upgrades

The directory at `/` lists profiles. Sign in at `/login` to manage your
account and profile. Administrators can manage all accounts and profiles.

For profile settings and player keys, see [Listening profiles](/guides/profiles).
For upgrading an existing Koito SQLite installation or restoring from backup,
follow [Multiuser operations](/guides/multiuser-operations).
