# Spine Sync for KOReader (`spine.koplugin`)

All-in-one, zero-config KOReader plugin for [Spine](https://github.com/abs3ntdev/spine): reading progress, two-way highlights & bookmarks, reading sessions, automatic shelf downloads, direct in-plugin library browsing, OPDS catalog auto-registration, background sync for in-progress books, and brick-proof over-the-air (OTA) self-updates.

## Features

- **Direct Spine Library Browser**: Browse **Currently Reading**, **My Shelves**, **Recently Added**, **Search Spine...**, or trigger a one-off **Download all books to Kobo** directly inside KOReader (`Tools → Spine Sync → Browse Spine Library`). Tapping a book downloads it (if not already on device), pre-seeds reading progress and highlights/bookmarks into `.sdr`, and opens it immediately. Long-press to download without opening.
- **Shelf & Full-Library Auto-Sync**: Automatically downloads books from a configured Spine shelf (default: `kobo`) or your entire Spine library (**All Books (entire library)**, v0.4.2+) into your Kobo download folder whenever Wi-Fi is already on (on Wi-Fi connect or wake from sleep), pre-seeding `.sdr` progress and highlights before first open. Never auto-deletes local files and never turns Wi-Fi on.
- **Reading Progress Sync**: Built-in progress sync (`PUT`/`GET /syncs/progress`) with crengine XPointer precision, regression protection, stale-push protection, configurable periodic sync while reading, and configurable auto-apply or confirmation prompt. Does not modify KOReader's built-in `kosync` plugin.
  - **Stale-Push Protection**: Tracks real local page turns (`onPageUpdate`) separately from programmatic remote pull jumps and persisted last-synced progress. Opening, closing, or putting a device to sleep without turning a page never pushes an unchanged or stale position back to Spine, so an idle Kobo cannot overwrite newer progress from another device. When a real page turn is pushed, the recorded page-turn timestamp is sent rather than the later sleep/close time.
  - **Periodic Sync While Reading (v0.4.4+)**: Silently pushes reading progress while you read after a configurable number of page turns (default: every 10 pages), on chapter changes, or whichever happens first, with an idle debounce and cooldown. Only runs when Wi-Fi is already on (never wakes Wi-Fi while reading).
- **Highlights & Bookmarks Sync**: Two-way sync (including deletions) between KOReader and Spine in a single round-trip per book.
- **Reading Sessions**: Reads KOReader's `statistics.sqlite3`, groups consecutive page turns within 5 minutes into sessions, and uploads each session to Spine. Starting in v0.4.3, tracks the last-sent duration (`seconds`) per session ID so quick resumes within the 5-minute merge window automatically re-upload the updated duration (with one-time 7-day recheck recovery for sessions recorded by earlier versions).
- **OPDS Catalog Auto-Registration**: Automatically registers or updates the `"Spine"` OPDS catalog in KOReader when `opds_url` is provided (or via **Tools → Spine Sync → Add/update Spine OPDS catalog**).
- **In-Progress Books Background Sweep**: When Wi-Fi is already online (on connect or wake from sleep), checks up to 20 recent in-progress EPUBs in one batch request (`POST /api/v1/koreader/sync/batch`) and updates their `.sdr` progress and annotations automatically.
- **Battery-Friendly Wi-Fi Behavior**:
  - Passive pulls and shelf auto-sync only run when Wi-Fi is **already on** (never turns Wi-Fi on, never downloads EPUBs on sleep).
  - Optional **Enable Wi-Fi to sync before sleep** (off by default, opt-in) briefly turns Wi-Fi on before suspending to push progress, highlights/bookmarks, and reading sessions, then turns Wi-Fi back off.
- **Over-the-Air (OTA) Plugin Self-Updates (v0.4.0+)**: Update `spine.koplugin` directly over Wi-Fi from your Spine server via **Tools → Spine Sync → Check for plugin update** without needing USB. When Wi-Fi is already connected, Spine also performs a passive check at most once every 24 hours and shows a single non-intrusive notice per new version (never turns Wi-Fi on, never runs on sleep). Every downloaded file is staged to `.update.tmp`, verified for exact size, SHA-256 checksum (via KOReader's `ffi/sha2`), Lua syntax (`loadfile()`), and valid `_meta.lua` metadata before atomically swapping live files with automatic `.bak` rollback on error. Local configuration files (`config.lua`, `spine_config.lua`, `spine_sync.lua`, `spine_sync_state.lua`) are never overwritten.
- **Pre-Configured Download**: When downloaded from Spine, `spine_config.lua` is bundled with your server URL, OPDS URL, username, and optional sync password so setup takes seconds.

## Installation

1. Unzip the downloaded archive into your KOReader `plugins/` directory so you have:
   ```text
   koreader/plugins/spine.koplugin/
   ├── _meta.lua
   ├── main.lua
   ├── README.md
   └── spine_config.lua   (optional, pre-fills defaults)
   ```
   - **Kobo**: `.adds/koreader/plugins/`
   - **Kindle**: `koreader/plugins/`
   - **Android**: `/sdcard/koreader/plugins/`
2. Restart KOReader.
3. Open **Tools → Spine Sync** to verify settings and tap **Test connection**.

## Menu Options (`Tools → Spine Sync`)

- **Browse Spine Library**: Browse Currently Reading, My Shelves, Recently Added, Search your Spine library, or tap **Download all books to Kobo** for a one-off full-library download without changing your auto-sync shelf.
- **Sync shelf to Kobo now** / **Sync all books to Kobo now**: Immediately download any missing books from your selected sync shelf (or entire Spine library when set to **All Books**) into your download folder (when Wi-Fi is on).
- **Sync current book now**: Pulls/pushes progress, runs 2-way highlights & bookmarks sync, and uploads reading sessions.
- **Sync all in-progress books now**: Sweeps up to 20 recent in-progress EPUBs in your reading history.
- **Choose sync shelf**: Pick **All Books (entire library)** or any Spine shelf to auto-sync (default: `kobo`).
- **Auto-sync shelf / library when Wi-Fi is on** *(default: ON)*: Automatically downloads new books from your sync shelf or entire library when Wi-Fi connects or on wake when Wi-Fi is already on.
- **Set download folder**: Configure where downloaded EPUBs are saved (default: `/mnt/onboard/Books/Spine` on Kobo, or `<koreader-data>/spine_books` elsewhere).
- **Auto-sync when Wi-Fi is on** *(default: ON)*: Automatically pulls on open/connect/resume and pushes on close/suspend when Wi-Fi is already online.
- **Periodic sync while reading** *(default: Every 10 pages)*: Configure silent mid-reading progress sync (`Off`, `Every N pages`, `Every chapter`, or `Every N pages or chapter`, with interval `1-200`). Only syncs when Wi-Fi is already online.
- **Enable Wi-Fi to sync before sleep** *(default: OFF)*: Opt-in setting to briefly turn on Wi-Fi on suspend, push current progress/highlights/sessions, and turn Wi-Fi back off.
- **Auto-apply remote progress** *(default: ON)*: Jump silently to newer remote progress (with a brief toast); turn off to prompt with a confirmation dialog instead.
- **Configure Spine account**: Set Server URL, Username, Sync Password (stored locally as an MD5 hash), and optional OPDS URL.
- **Add/update Spine OPDS catalog**: Manually add or update the `"Spine"` entry in KOReader's OPDS server list.
- **Test connection**: Verify server reachability and credentials.
- **Check for plugin update**: Check your Spine server for a newer version of `spine.koplugin`, stage and verify all plugin files (size, SHA-256, Lua syntax), atomically install the update, and prompt to restart KOReader.
- **Status & diagnostics**: View plugin version, connection state, sync shelf, download folder, and local book index summary.

## Privacy & Storage

- Settings (`server_url`, `username`, `auth_key`, `download_dir`, `sync_shelf_slug`, `auto_sync_shelf`, etc.) are stored in KOReader's settings directory as `spine_sync.lua`.
- `spine_sync_state.lua` stores account-specific progress (including pending offline turns) and uploaded session IDs, plus a local file hash cache. Switching servers or users starts a new reading-session window; KOReader's statistics database has no account identifiers.
- Each `.sdr` stores its server/user and book identity, annotation keys and revision. A new sidecar first syncs without sending deletions. The plugin skips sidecars owned by another account and, after an account change, unmarked sidecars with existing reading data. Use separate book copies for separate accounts.
- Server byte limits still apply. When Spine echoes a truncated highlight or note, the plugin keeps the full local value. Keep the original `.sdr` to retain text beyond the server limit.
- New downloads require a partial MD5 from Spine. The plugin verifies the staged file against it and the advertised size before renaming. Another edition with the same filename gets a checksum suffix instead of replacing the original.
