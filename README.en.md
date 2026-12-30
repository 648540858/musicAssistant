# MusicAssistant

A self-hosted local music library manager with an embedded Web UI, designed for deployment on fnOS.

**Languages**: [简体中文](README.md) · [English] (this file)

---

## What this project does

MusicAssistant manages a local music file library: it scans music directories to build a song catalog, completes song metadata (title, artist, album, year, lyrics, cover), and provides editing, playback, organizing and cleanup capabilities, with integration into fnOS Music favorites and playlists. Every write operation can be undone.

## Main features

- **Library scanning**: scans music directories to build a catalog of songs, artists and albums; rescans only process changed files, and interrupted scans can resume.
- **Metadata completion**: searches QQ Music, Kugou, NetEase, Kuwo, LRCLIB and iTunes for matching songs, compares candidates and fills fields as selected (missing fields only by default).
- **Lyrics and covers**: writes lyrics, embeds album covers; supports uploading replacement covers and rollback.
- **Per-song editing**: edit dialog for all tag fields, with playback preview.
- **Playback**: built-in playback view with synced scrolling lyrics, cover background, playback controls and volume.
- **Organize and cleanup**: detects duplicate songs and albums; organizes file names and directory structure by template, skipping conflicts automatically.
- **fnOS Music integration**: favorite / unfavorite, playlist management (create, delete, add, move), list search and paginated playback, backup and import of playlists and favorites.
- **Operation history**: every edit, scrape and organize operation is recorded and can be undone in one step.

Supported formats: MP3, FLAC, DSF/DFF/APE, WMA, M4A, OGG, WAV, AIF/AIFF.

## Screenshots

<!-- Screenshot placeholders: insert UI screenshots here (recommended location: docs/screenshots/) -->

<!-- Library view: ![Library view](docs/screenshots/library.png) -->

<!-- Edit dialog: ![Edit dialog](docs/screenshots/edit.png) -->

<!-- Player view: ![Player view](docs/screenshots/player.png) -->

<!-- Settings page: ![Settings page](docs/screenshots/settings.png) -->

## Running

### Local run

```bash
go build -o musicassistant ./cmd/musicassistant
./musicassistant --root /path/to/music --data-dir ./var --port 127.0.0.1:8080
```

Open `http://127.0.0.1:8080/`.

### Deploy as an fnOS native app

```bash
./musicassistant \
  --root /vol1/music \
  --socket /var/apps/musicassistant/target/app.sock \
  --base-url /app/musicassistant \
  --data-dir /var/apps/musicassistant/var/data
```

Or deploy the fpk built by `build.sh` (see the Development section).

### Common options

```text
--root PATH              music root; repeatable
--port HOST:PORT         listen TCP address
--socket FILE            listen on a Unix socket (fnOS gateway mode)
--base-url /app/name     route base path (fnOS gatewayPrefix)
--data-dir DIR           database and cache directory
--provider qq,kugou      provider order
--overwrite missing      missing | all | replace
--fnmusic-url URL        fnOS Music address
--fnmusic-user USER      fnOS Music account
--fnmusic-pass PASS      fnOS Music password
```

Run `./musicassistant --help` for the full option list.

## Development

### Build fpk

All C dependencies are vendored in `third_party/` (FFmpeg n9.0, libopus 1.5.2, Chromaprint 1.5.1 headers plus x86_64/aarch64 static libraries). By default the build compiles locally with Go + gcc (CGO) and packages the `.fpk` — no Docker, external paths, or `fnpack` required (falls back to the same manual packaging layout when `fnpack` is missing):

```bash
./build.sh             # compile and package x86 + arm
./build.sh x86
./build.sh arm
./build.sh --prebuilt  # package prebuilt/ binaries without compiling
BUILD_WEB=1 ./build.sh # rebuild the frontend with npm first (default: tracked webdist)
```

Produces `musicassistant-x86.fpk` and `musicassistant-arm.fpk`; binaries are written to `build/bin/<arch>/musicassistant` (gitignored, `prebuilt/` is not overwritten). Binaries are fully statically linked (`-linkmode external -extldflags "-static"`), so they do not depend on the target's glibc version.

Toolchain: `go`, `gcc`, `g++`, `pkg-config`, and static C libraries (Debian/Ubuntu: `libc6-dev`; openSUSE: `glibc-devel-static`; Fedora: `glibc-static`); arm builds also need aarch64 cross `gcc`/`g++` with static libraries (on SUSE: `cross-aarch64-gcc16` + `cross-aarch64-glibc-devel`; `aarch64-linux-gnu-gcc` / `aarch64-suse-linux-gcc` are auto-detected, or override with `ARM_CC`/`ARM_CXX`).

If the build environment for an architecture is missing, `./build.sh` skips that architecture and prints installation commands for SUSE/openSUSE, Fedora, Debian and Ubuntu instead of falling back to `prebuilt/`. To package prebuilt binaries explicitly, run `./build.sh --prebuilt [all|x86|arm]`.

To upgrade the C dependencies, optionally run `./scripts/build-cdeps.sh [all|amd64|arm64]` to rebuild `third_party/` from pinned source tarballs (not needed for normal packaging).

---

## License & Disclaimer

This project is licensed under the **MIT License** — see [LICENSE](LICENSE).

### Disclaimer

**Third-party services used by this tool**:

- **QQ Music, Kugou, NetEase, Kuwo**: song search metadata, lyrics and cover art fetched via their web endpoints (unofficial, not public APIs);
- **LRCLIB**: open lyrics library, public API;
- **iTunes Search API**: Apple's public search API.

**Potential legal risks** (borne by the user):

1. **Copyright**: lyrics and cover art are copyrighted works. Content is written only into your local files for personal, private use; no commercial use, redistribution or republication.
2. **Terms of service**: calling the above platforms' web endpoints may violate their terms; endpoints may stop working or be restricted at any time.
3. **Data compliance**: do not mass-scrape; large-scale scraping of third-party platform data may carry risks under the Anti-Unfair Competition Law, Data Security Law, etc.
4. **No warranty**: the software is provided "AS IS", without any warranty; the authors are not liable for any loss, data issues or legal disputes arising from its use.
