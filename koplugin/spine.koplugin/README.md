# Spine Sync for KOReader (`spine.koplugin`)

Bidirectional sync for KOReader highlights, notes, bookmarks, and reading sessions with your [Spine](https://github.com/abs3ntdev/spine) server.

## Features

- **Highlights & Bookmarks Sync**: Two-way sync (including deletions) between KOReader and Spine in a single round-trip per book.
- **Reading Sessions**: Reads KOReader's `statistics.sqlite3`, groups consecutive page turns within 5 minutes into sessions, and uploads each completed session once to Spine.
- **Auto-Sync**: Silently syncs when closing a book, suspending the device, or reconnecting to Wi-Fi (no prompts when offline).
- **Pre-Configured Download**: When downloaded from Spine, `spine_config.lua` is bundled with your server URL and username so setup takes seconds.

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

## Configuration

Open **Tools → Spine Sync → Configure server & credentials** to set:

- **Server URL**: Your Spine base URL (e.g. `https://spine.example.com`)
- **Username**: Your Spine KOSync username
- **Sync Password**: Your Spine KOSync password (stored locally as an MD5 hash)

## Privacy & Storage

- Settings are stored in KOReader's settings directory as `spine_sync.lua`.
- Sync state (last-known synced keys per book and uploaded session IDs) is stored in `spine_sync_state.lua`.
