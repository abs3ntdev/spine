# Spine Sync 0.5.3 for KOReader (`spine.koplugin`)

KOReader plugin for [Spine](https://github.com/abs3ntdev/spine). Open **Tools → Spine Sync** to configure an account, sync a book or upload older records.

**Upgrading to 0.5.3:** Update your Spine server first. Migration 17 adds optional bookmark edit timestamps so older notes cannot overwrite newer timestamped edits. Then select **Tools → Spine Sync → Check for plugin update** for the over-the-air (OTA) update and restart KOReader.

## Uploading history and saved annotations

Both bulk actions show the destination user and server and require confirmation. Keep KOReader awake and online until the report appears. The plugin yields between requests and database slices, but each HTTP request is synchronous. Closing the book, suspending or switching accounts cancels queued work. Start a new confirmed upload to retry; bulk uploads never resume automatically.

HTTP 401 or 403 stops the entire upload, including any remaining books and phases. The report includes work already acknowledged by Spine. Check your username, sync password and permissions, then use **Test connection** before retrying.

- **Upload full reading history** reads `statistics.sqlite3` read-only, including old books no longer on the device. It checks sidecar ownership first, then sends grouped sessions, page timers and finally explicit Finished and On hold dates. This lets Spine check for later reading. A book with missing timer receipts waits for a confirmed retry before sending its status. Books without timers can still send their status, including when statistics were never enabled. The account boundary still applies.
- **Upload saved highlights and bookmarks** sends local highlights, notes and bookmarks, including completed books, without a revision check or the 20-book sweep limit. This is upload-only: it sends no deletion keys, applies no remote changes and does not change normal two-way sync baselines. A server tombstone can still prevent restoration. Uses the open reader's current list and saved `annotations` with supported string positions for closed books. Both actions look for settings via the open book, KOReader history and EPUBs directly in the download directory. They do not recursively search the filesystem or reconstruct missing sidecars.
- **Book diagnostics and retry** lists the current book and up to 100 recent book results by partial MD5. Select a book to inspect results or confirm another history or saved-annotation upload for just that book. A retry can resend accepted records with the same identities. Check your server version if page uploads report HTTP 404.

### What automatic sync sends

Automatic statistics stay within the last 90 days and the current account window. Close checks the open book; connect and resume rotate through up to eight books per pass. Each pass sends at most one page request (up to 500 timers) while connected. Suspend and periodic progress sync send **no** page requests.

New timers and status dates take priority. When space allows, the plugin rechecks up to 500 older timers for one book per pass. It resends visits that grew longer after a KOReader merge. After upgrading, it may also resend each timer once if it has no record of the duration Spine accepted. Spine keeps the longest duration per visit, so retries don’t double-count time or shorten visits. Use **Upload full reading history** for older records or after rebuilding the statistics database.

`POST /api/v1/stats/koreader/pages` supplies page detail and book status dates, **not** session totals. Both automatic and historical sync send grouped checkpoints to `PUT /api/v1/stats/sessions` using the same device/document/start IDs as 0.4.6. A group crossing the start of the automatic window is skipped rather than counted under a second ID. Use the full upload to include it when eligible. Statistics must be enabled in KOReader for timers to exist.

Only explicit KOReader `summary.status` values `complete` (Finished) and `abandoned` (On hold) sync with a valid `modified` calendar date (`YYYY-MM-DD`). This is the last summary edit date: changing a rating or review can change it. The plugin never infers a status from percentage, last page or inactivity. Both marks block position sync even if the date is invalid.

With auto-sync enabled, closing a book saves its pending status for the current account, even offline or while another sync is busy. On reconnect or resume, the plugin rechecks the file hash, sidecar owner, status and date without reopening the book in the reader. After a full 500-timer batch, the status waits until a later sync can check for more rows. A hold requires `on_hold: true`, not `finished: true`. Unconfirmed marks retry in rotation without replaying the whole book’s history. For older dates, use **Upload full reading history**.

## Features

- **Direct Spine Library Browser**: Browse **Currently Reading**, **My Shelves**, **Recently Added**, **Search Spine...**, or trigger a one-off **Download all books to Kobo** directly inside KOReader (`Tools → Spine Sync → Browse Spine Library`). Tapping a book downloads it (if not already on device), pre-seeds reading progress and highlights/bookmarks into `.sdr`, and opens it immediately. Long-press to download without opening.
- **Shelf & Full-Library Auto-Sync**: Automatically downloads books from a configured Spine shelf (default: `kobo`) or your entire Spine library (**All Books (entire library)**, v0.4.2+) into your Kobo download folder whenever Wi-Fi is already on (on Wi-Fi connect or wake from sleep), pre-seeding `.sdr` progress and highlights before first open. Never auto-deletes local files and never turns Wi-Fi on.
- **Reading Progress Sync**: Built-in progress sync (`PUT`/`GET /syncs/progress`) with crengine XPointer precision, regression protection, stale-push protection, configurable periodic sync while reading, and configurable auto-apply or confirmation prompt. Does not modify KOReader's built-in `kosync` plugin.
  - **Offline reading**: The plugin saves only the latest pending page turn per book, with its original time. On open, reconnect or resume, auto-sync retries the open book’s turn before pulling progress. It also retries at most one other closed book per pass, rotating even after failures. Remote jumps don’t count as page turns.
  - **First open**: If a download includes only a percentage, auto-sync uses it on first open, even offline. A newer server position takes precedence. **Auto-apply remote progress** controls whether KOReader jumps or asks first.
  - **Periodic Sync While Reading (v0.4.4+)**: Silently pushes reading progress while you read after a configurable number of page turns (default: every 10 pages), on chapter changes, or whichever happens first, with an idle debounce and cooldown. Only runs when Wi-Fi is already on (never wakes Wi-Fi while reading).
- **Highlights & Bookmarks Sync**: Two-way sync includes deletions. A content fingerprint detects local edits even when annotation IDs and the server revision haven’t changed. Older books without fingerprints may sync once to establish one. When KOReader statistics are enabled, sync refreshes highlight and note counts for open and closed books where supported.
- **Reading Sessions**: Groups page turns in KOReader's `statistics.sqlite3` within 5 minutes of each other. Overlapping timers count once. Sessions under 10 active seconds stay local until more reading brings them to the minimum. If a session grows after upload, the plugin sends the new duration under the same session ID.
- **OPDS Catalog Auto-Registration**: Automatically registers or updates the `"Spine"` OPDS catalog in KOReader when `opds_url` is provided (or via **Tools → Spine Sync → Add/update Spine OPDS catalog**).
- **Background sync**: On connect or resume, the plugin checks up to 20 recent closed EPUBs in one batch. It exchanges annotations for at most two of them per pass, rotating through the rest on later passes. Finished and On hold books with local annotation edits qualify without changing their reading position.
- **Connectivity**: A reachable Spine server on your LAN is enough; no public Internet or DNS check is needed. On resume or connect, the plugin checks for a connection up to three times at two-second intervals without turning on Wi-Fi. It never downloads books on suspend.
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
- **Sync current book now**: Syncs position unless the book is Finished or On hold, syncs highlights and bookmarks, and uploads recent sessions, page timers and eligible status dates.
- **Sync all in-progress books now**: Checks up to 20 recent closed EPUBs without the automatic two-book annotation limit.
- **Choose sync shelf**: Pick **All Books (entire library)** or any Spine shelf to auto-sync (default: `kobo`).
- **Auto-sync shelf / library when Wi-Fi is on** *(default: ON)*: Automatically downloads new books from your sync shelf or entire library when Wi-Fi connects or on wake when Wi-Fi is already on.
- **Set download folder**: Configure where downloaded EPUBs are saved (default: `/mnt/onboard/Books/Spine` on Kobo, or `<koreader-data>/spine_books` elsewhere).
- **Auto-sync when Wi-Fi is on** *(default: ON)*: Syncs on open, connect and resume, and uploads changes on close or suspend when connected.
- **Periodic sync while reading** *(default: Every 10 pages)*: Configure silent mid-reading progress sync (`Off`, `Every N pages`, `Every chapter`, or `Every N pages or chapter`, with interval `1-200`). Only syncs when Wi-Fi is already online.
- **Enable Wi-Fi to sync before sleep** *(default: OFF)*: Only available on non-Android devices that support seamless Wi-Fi toggling. With auto-sync enabled, the plugin can start Wi-Fi on suspend only if the radio is off and idle. It waits for a confirmed connection before uploading and turns off only Wi-Fi it started.
- **Auto-apply remote progress** *(default: ON)*: Jump silently to newer remote progress (with a brief toast); turn off to prompt with a confirmation dialog instead.
- **Configure Spine account**: Set Server URL, Username, Sync Password (stored locally as an MD5 hash), and optional OPDS URL.
- **Add/update Spine OPDS catalog**: Manually add or update the `"Spine"` entry in KOReader's OPDS server list.
- **Test connection**: Verify server reachability and credentials.
- **Check for plugin update**: Check your Spine server for a newer version of `spine.koplugin`, stage and verify all plugin files (size, SHA-256, Lua syntax), atomically install the update, and prompt to restart KOReader.
- **Status & diagnostics**: View plugin version, connection state, sync shelf, download folder, and local book index summary.

## Privacy & Storage

- Authenticated API requests and downloads send the existing device ID in `X-Spine-Device-ID` to the configured Spine server for the device dashboard. The plugin does not forward credentials or this header to external URLs or follow redirects. Configure the final server URL directly.
- Settings (`server_url`, `username`, `auth_key`, `download_dir`, `sync_shelf_slug`, `auto_sync_shelf`, etc.) are stored in KOReader's settings directory as `spine_sync.lua`.
- `spine_sync_state.lua` stores account-specific progress (including pending offline turns), session acknowledgements, page cursors, pending book paths and hashes, status receipts and recent book results, plus a local file hash cache. Switching servers or users starts a new statistics window even when switching back. KOReader timers have no account identifiers. The first configured account can import pre-existing history. After a switch, even confirmed uploads exclude older timers and status dates on or before the switch day (there is no time of day). If the database is unreadable at the switch, timers already present at the next successful read stay local. Keep separate KOReader profiles for separate users.
- Each `.sdr` stores its server/user and book identity, annotation keys, content fingerprint and revision. A new sidecar first syncs without sending deletions. The plugin skips sidecars owned by another account and, after an account change, unmarked sidecars with existing reading data. Use separate book copies for separate accounts.
- Highlights and notes sync at full length. If an older Spine server echoes the exact truncated prefix, the plugin keeps the full local value. Keep the original `.sdr` when using older servers.
- New downloads require a partial MD5 from Spine. The plugin verifies the staged file against it and the advertised size before renaming. Another edition with the same filename gets a checksum suffix instead of replacing the original.
