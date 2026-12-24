# MusicAssistant

A self-hosted local music library manager with an embedded Web UI, designed for the fnOS iframe gateway.

**Languages**: [简体中文](README.md) · [English] (this file) · Contributions for other languages welcome via Issue / PR

---

## Feature overview

- 📚 **Incremental scanning**: SQLite-backed songs / artists / albums; unchanged files are skipped; interrupted scans resume
- 🔍 **Multi-source metadata scraping**: QQ Music, Kugou, NetEase, Kuwo, LRCLIB, iTunes — candidate comparison with field-level apply
- ✏️ **Editing & undo**: single-song edit dialog (cover upload / rollback), every operation recorded in history and undoable
- 🎵 **Built-in playback**: synced scrolling lyrics, blurred-cover background, preview cache, fnOS favorites / playlist management
- 🧹 **Organize & cleanup**: duplicate detection (tracks / albums), template-based organize (preview → apply, undoable)

## Features in detail

### Library, scanning & operation history

- Songs, artists, albums, field provenance and operations are stored in SQLite (`<data-dir>/library.db`, WAL mode); the legacy `index.json` is migrated automatically.
- Incremental scan: unchanged files (same size + mtime) are skipped; new/changed files are re-read and committed in batches; deleted files are removed only after a full traversal; interrupted scans resume without re-reading committed files.
- Field provenance tracking: every tag field records its source (`local`, `qq`, `kugou`, `user`).
- Operation history: manual edits, scrapes, metadata writes and organize moves are recorded; every operation can be undone from the UI or via `POST /api/undo`.

### Metadata scraping & completion

- Providers: QQ Music, Kugou, NetEase, Kuwo (web endpoints), LRCLIB (open lyrics library), iTunes Search API; per-provider throttling plus a 10-minute in-memory cache.
- Candidate comparison: `GET /api/metadata/candidates?path=...` returns the best match from each provider with a score and confidence (high / medium / low).
- Field-level preview and apply: pick a candidate, tick fields (title, artist, album, year, lyrics, cover); by default only missing fields are filled, with optional overwrite; atomic tag writes with undo snapshots.
- Supported formats: MP3, FLAC, DSF/DFF/APE (ID3-prefixed), WMA (ASF), M4A, OGG, WAV (read), AIF/AIFF (read).
- Legacy `/api/scrape`, `/api/scrapeBatch` and `/api/edit` remain available and also record history while preserving unrelated tag fields.

### Edit dialog & playback

- The edit dialog shows the current embedded cover and supports uploading a replacement image (`/api/cover`, `/api/cover/upload`); covers can be rolled back, all with history / undo support.
- Playback view: hides the edit form while playing — large cover, blurred-cover background, lyrics/tags tabs, progress seek, prev/next/play controls, volume, synced scrolling lyrics and full tag display.
- Playback audio uses a 96kbps MP3 compressed preview cache (`audio-cache/`, 2GB LRU) for fast start and instant replays; browser-friendly formats stream via HTTP Range, while FLAC/DSF/DFF/APE/WMA/AIFF are transcoded by ffmpeg (the x86 fpk bundles `bin/ffmpeg`, or ffmpeg is auto-detected from PATH / `--ffmpeg`).

### fnOS Music integration

- Configure a dedicated fnOS Music account under "Settings → fnOS account" or in "Playlists" (the server address is taken from the current server automatically; can also be overridden via `--fnmusic-*` or `data-dir/fnmusic.json`).
- Library cards, the edit dialog and the player show fnOS favorite status, with favorite / unfavorite support.
- Playlist management: create, delete, add songs, move songs, view playlist contents.
- Favorite lists and playlist details support search, pagination (50 per page, scales to thousands of songs) and in-list playback; "Play all" queues the whole list and plays the first song.
- Playlists and favorite lists both support backup / import (JSON).
- Playlist covers are taken from the first song in the playlist that has a valid cover (invalid cover IDs are filtered, falling back to the album cover).
- When the login token expires, it is automatically refreshed with the saved account credentials and the request retried once; concurrent requests share a single renewal.

### Organize & cleanup

- Duplicate detection: `GET /api/duplicates` (duplicate tracks and albums; the UI compares metadata, format, size and duration differences directly).
- Template organize: `POST /api/organize/preview` (dry-run) and `POST /api/organize/apply`; variables `{artist}`, `{album}`, `{title}`, `{year}`, `{track}`, `{disc}`, `{ext}`, `{format}`, `{filename}`; conflicts are skipped; batches are recorded in operation history and can be undone.

### Settings

- The toolbar "Settings" entry: fnOS Music account config, scrape database toggles (QQ / Kugou / NetEase / Kuwo), lyrics / metadata scoring weights (title / artist / cover / lyrics, auto-normalized on save).
- Settings persist in `<data-dir>/settings.json` and survive restarts.

## Quick start (local)

```bash
go build -o musicassistant .
./musicassistant --root /path/to/music --data-dir ./var --port 127.0.0.1:8080
```

Open `http://127.0.0.1:8080/`.

## Run as an fnOS native app (Unix socket + iframe)

```bash
./musicassistant \
  --root /vol1/music \
  --socket /var/apps/musicassistant/target/app.sock \
  --base-url /app/musicassistant \
  --data-dir /var/apps/musicassistant/var/data
```

Or deploy the fpk built by `build.sh` (see below).

## CLI options

```text
--root PATH              music root; repeatable
--port HOST:PORT         listen TCP address (local dev default 127.0.0.1:8080)
--socket FILE            listen on this Unix socket (fnOS gateway mode)
--base-url /app/name     route base path (fnOS gatewayPrefix)
--data-dir DIR           SQLite DB / cache directory
--provider qq,kugou      provider order
--proxy URL              provider HTTP proxy (best-effort)
--overwrite missing      missing | all | replace
--fnmusic-url URL        fnOS Music address (e.g. http://192.168.1.10:5666/music)
--fnmusic-user USER      fnOS Music dedicated account
--fnmusic-pass PASS      fnOS Music dedicated account password
```

## Package layout (`musicassistant/`)

```text
musicassistant/
├── manifest
├── ICON.PNG / ICON_256.PNG
├── config/privilege, config/resource
├── wizard/install
├── app/
│   ├── bin/musicassistant
│   └── ui/config, ui/images/
└── cmd/ (main, install/upgrade/uninstall/config lifecycle scripts)
```

## Build fpk

```bash
./build.sh            # builds both x86 and arm
./build.sh x86
./build.sh arm
```

Produces `musicassistant-x86.fpk` and `musicassistant-arm.fpk`.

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
