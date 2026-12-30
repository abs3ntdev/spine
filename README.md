<img src="web/public/logo.svg" alt="" width="96">

# Spine

Streamlined self-hosted EPUB library, Hardcover metadata manager, manual MAM acquisition pipeline, and KOSync/OPDS sync hub built with Go 1.27, PostgreSQL 18, River, and React.

## Features

- **Ebook Library & Device Variants**: Stores EPUB books with standard and e-ink optimized (`picco`) variants, covers, shelves, and full-text search powered by PostgreSQL 18.
- **Cross-Device KOReader Progress Sync (KOSync)**: Compatible sync server with hash tracking across both standard and Picco variants (plus metadata revisions), regression protection, progress event auditing, and unlinked sideload linking.
- **OPDS 1.2 Catalog**: Token-authenticated standard (`/opds/t/<token>`) and Picco (`/opds/t/<token>/picco`) OPDS feeds per user, plus HTTP Basic Auth support.
- **Hardcover Integration**: Metadata search/enrichment, cover downloads, Want-to-Read (WTR) syncing, and reading-progress push with AES-256-GCM encrypted per-user tokens.
- **Acquisition Pipeline**: Prowlarr release search and qBittorrent download monitoring with archive extraction and configurable remote-to-local path mapping.

## Books in multiple series

Migration 11 runs on startup. It keeps each book’s existing series and position as its primary membership without rewriting EPUBs or contacting Hardcover.

As an admin, open **Series → Refresh series from Hardcover**, select linked books, then choose **Replace series**. Each successful refresh replaces all series memberships, including manual overrides, and removes only the series lock. Hardcover’s featured series becomes the new primary when available. Books with no series are skipped. Skips and failed lookups leave existing series and locks intact.

Spine writes all series as collections in EPUB 3 and the primary series as Calibre tags in both EPUB 2 and 3. If the series change, Spine rewrites the EPUB and records its new KOSync hash. Old hashes stay linked so existing downloads still sync.

## Requirements

- **PostgreSQL 18+** (uses native `uuidv7()` and built-in `tsvector` — no superuser extensions required)
- **Go 1.27+** and **Node 24+ / pnpm 10+** (only when building from source)

Toolchain versions for local development are pinned in `mise.toml`:

```bash
mise install
```

## Unraid / UnPlex Deployment

Pre-built multi-arch (`linux/amd64`, `linux/arm64`) images are published to GitHub Container Registry on every push to `main` and every `v*` release tag:

```text
ghcr.io/abs3ntdev/spine:latest
```

### 1. Prepare External PostgreSQL 18 (UnPlex Postgres 18)

Create a dedicated role and database on your existing PostgreSQL 18 server (no superuser privileges or extensions are required — Spine runs River and Goose migrations automatically at startup):

```sql
CREATE ROLE spine WITH LOGIN PASSWORD 'replace-with-strong-password';
CREATE DATABASE spine OWNER spine;
```

> If you prefer sharing an existing database, set `SPINE_DATABASE_SCHEMA=spine` and grant `CREATE` on the database to the `spine` role; Spine will create and isolate its tables inside that schema.

### 2. Container Configuration (Unraid Docker / Compose)

| Setting | Value | Notes |
| --- | --- | --- |
| **Repository** | `ghcr.io/abs3ntdev/spine:latest` | Multi-arch image with embedded web UI and `/healthz` healthcheck |
| **Port** | `8080` → `8080` | Web UI, OPDS, and KOSync all run on this port |
| **Volume `/data`** | `/mnt/user/appdata/spine` | Stores `library/`, `covers/`, and `cache/` (or mount `/mnt/user/books` directly to `/data/library`) |
| **Volume `/downloads`** *(optional)* | `/mnt/user/downloads` | Read-only mount for qBittorrent / MAM download imports |

### 3. Required & Recommended Environment Variables

| Variable | Example / Default | Required | Description |
| --- | --- | --- | --- |
| `PUID` | `99` | Recommended | Unraid `nobody` UID (`99`). The entrypoint drops root via `gosu` and fixes top-level `/data` ownership without slow recursive `chown`. |
| `PGID` | `100` | Recommended | Unraid `users` GID (`100`). |
| `TZ` | `America/Los_Angeles` | Recommended | Container timezone for logs and timestamps. |
| `SPINE_DATABASE_URL` | `postgres://spine:pass@postgres:5432/spine?sslmode=disable` | **Yes** | PostgreSQL 18 connection URI. |
| `SPINE_SECRET_KEY` | `$(openssl rand -hex 32)` | **Yes** | 32+ char key used to encrypt stored per-user Hardcover tokens (AES-256-GCM). Must stay stable across restarts. |
| `SPINE_PUBLIC_BASE_URL` | `https://books.example.com` | Recommended | External URL advertised in Settings for OPDS and KOSync links (especially behind a reverse proxy). |
| `SPINE_AUTH_COOKIE_SECURE` | `true` | Recommended | Set `true` behind HTTPS reverse proxies; set `false` only for plain-HTTP LAN access. |
| `SPINE_DATABASE_SCHEMA` | `public` | No | Case-sensitive schema for Spine and River. Overrides the connection URL's `search_path`, including when set to `public`. |
| `SPINE_LIBRARY_DIR` | `/data/library` | No | Managed EPUB storage directory. |
| `SPINE_COVERS_DIR` | `/data/covers` | No | Extracted/downloaded cover storage directory. |
| `SPINE_CACHE_DIR` | `/data/cache` | No | Picco variant cache and upload/archive staging directory. |

**Upgrading Spine:** Stop all old instances and back up PostgreSQL and your library before starting the new version. Spine runs migrations at startup. Reading sessions now use `(user_id, device_id, session_id)` as their unique key. Migration 9 flags smoothed progress updates so they don’t override Finished marks. Migration 10 adds device activity and EPUB transfer records. Do not run older versions against the migrated database.

**Upgrading from a URL `search_path`:** If you used `search_path` in `SPINE_DATABASE_URL` to select your library, set `SPINE_DATABASE_SCHEMA` to the existing schema name (exact case, e.g. `SpineBooks`) and remove `search_path` from the URL before restarting. With the default `public`, Spine stops before migrations if the URL would select Spine tables in another schema. Empty or unrelated paths still use `public`. To switch to `public` intentionally, remove `search_path` and leave the schema set to `public`. This does not move your data.

**First admin:** Leave `SPINE_AUTH_BOOTSTRAP_USERNAME` and `SPINE_AUTH_BOOTSTRAP_PASSWORD` unset or empty for first-run setup in the web UI. Complete setup before exposing Spine to other users. Both example files contain placeholder bootstrap credentials; remove them before starting. To opt in to automatic setup, set both values with a unique, strong password. Spine uses them for the initial admin and KOSync login only when no users exist. Remove the variables afterward; changing them does not reset an existing password.

Optional integrations:

| Variable | Example | Description |
| --- | --- | --- |
| `SPINE_HARDCOVER_DEFAULT_TOKEN` | `eyJ...` | Fallback Hardcover API token for shared metadata lookups (each user can also save their own token in Settings). |
| `SPINE_PROWLARR_URL` | `http://prowlarr:9696` | Prowlarr base URL for release search. |
| `SPINE_PROWLARR_API_KEY` | `...` | Prowlarr API key. |
| `SPINE_PROWLARR_INDEXER_IDS` | `1,4` | Optional comma-separated Prowlarr indexer IDs (e.g. MAM). |
| `SPINE_QBITTORRENT_URL` | `http://qbittorrent:8080` | qBittorrent WebUI URL. |
| `SPINE_QBITTORRENT_API_KEY` | — | Preferred on qBittorrent 5.2+. When set, Spine uses Bearer authentication and skips username/password login. Leave empty for cookie login. |
| `SPINE_QBITTORRENT_USERNAME` | `admin` | qBittorrent WebUI username. |
| `SPINE_QBITTORRENT_PASSWORD` | `...` | qBittorrent WebUI password. |
| `SPINE_QBITTORRENT_CATEGORY` | `books` | Category applied to torrents queued by Spine. |
| `SPINE_QBITTORRENT_PATH_MAPS` | `/data/torrents=/downloads` | Comma-separated `remote=local` prefix mappings for completed torrents (see below). |

### 4. Configuring `SPINE_QBITTORRENT_PATH_MAPS`

When qBittorrent reports a completed torrent path inside *its* container (for example `/data/torrents/books/Author - Book`), Spine rewrites the longest matching prefix to the path mounted inside the Spine container before scanning/extracting EPUBs:

```env
SPINE_QBITTORRENT_PATH_MAPS=/data/torrents=/downloads
```

Multiple mappings can be separated by commas:

```env
SPINE_QBITTORRENT_PATH_MAPS=/data/torrents/books=/downloads/books,/data/torrents=/downloads
```

If Spine and qBittorrent mount the exact same path (e.g., `/mnt/user/downloads:/downloads` in both containers), you can leave `SPINE_QBITTORRENT_PATH_MAPS` empty.

### 5. Connecting KOReader, CrossPoint & CrossInk (Kobo / BOOX Picco)

Use a separate Spine account for each person. In **Settings → Devices & sync**, copy your personal catalog URLs and **Sync Username**, and set a **Device sync password (KOSync)**. Use these credentials on all your readers. Keep the tokenized catalog URLs private.

#### OPDS browsing and downloads

Open the standard or Picco catalog to find **Continue Reading**, **Recently Finished** and **Next in Series**. **Next in Series** suggests the next available volume after the highest one you’ve finished, skipping series with a book in progress. Catalogs offer JPEG thumbnails (up to 192 px) alongside full covers.

Compatible clients can resume interrupted EPUB downloads from OPDS, the KOReader API or the web library. With `Range` and `If-Range`, Spine resumes only if the file’s SHA-256 `ETag` still matches. Otherwise it sends the full file.

#### CrossPoint / BOOX Picco

1. Open **Settings → Connectivity → CrossPoint Sync**. Paste the **CrossPoint Sync Server URL** (`https://books.example.com`) into **Sync Server URL**. Existing `https://books.example.com/kosync` setups also work. Set **Server Type** to **CrossPoint** or **Other**. Plain **KOSync** omits CrossPoint extensions. Set **Document Matching** to **Binary** (partial MD5), enter your credentials and select **Authenticate**, not **Sign Up**.
2. Enable **Sync Clippings**. Open a book and select **Sync Progress** in the reader menu. On supported firmware this also syncs bookmarks and uploads reading sessions. Rich positions are sent when available.
3. Under **Settings → Connectivity → OPDS**, add `https://books.example.com/opds/t/<your-token>/picco`. Where available, choose **Filename format → Server Filename** to keep Spine’s Picco aliases (up to 100 bytes before `.epub`). Picco book lists show up to 10 books per page. Use the next/previous arrows to browse.

The CrossPoint mobile companion can use the same server URL and sync credentials for progress and clipping lists, note edits, ratings, reading stats, annual goals and session export. This is not a full replacement for CrossPoint Sync’s external connectors. If another device has edited a note, reload the current revision before saving again.

#### [CrossInk v2.1.0](https://github.com/uxjulia/CrossInk/blob/v2.1.0/docs/reading-stats-sync.md)

1. Open **Settings → System → Sync Server**. Enter the same base URL as stock CrossPoint (`https://books.example.com`). Set **Server Type** to **CrossPoint** and **Document Matching** to **Binary**.
2. Enter your Spine sync username and device sync password. Select **Authenticate**, not **Sign Up**. Under **What to Sync**, enable **Reading Stats** (off by default) and optionally **Clippings**.
3. Open **File Transfer → Sync Server**. **Sync Reading Stats** uploads stats without moving your reading position. **Sync Books** syncs the full library, including progress, then syncs changes incrementally. It does not download EPUBs. **Nearby Device** syncs directly between readers, not with Spine.

#### KOReader

- **Bundled [Spine Sync 0.5.3](koplugin/spine.koplugin/README.md)** syncs progress, highlights, bookmarks and reading sessions. Download `spine.koplugin.zip` from **Devices & sync**, unzip it into `koreader/plugins/` and restart KOReader. In **Tools → Spine Sync**, use **Configure Spine account** if needed (server `https://books.example.com`, without `/kosync`), then **Test connection**. The plugin registers the bundled OPDS URL as **Spine**. Use **Add/update Spine OPDS catalog** to refresh it.
- **Native progress sync** needs no extra plugin. Set **Tools → Progress sync → Custom sync server** to `https://books.example.com/kosync`, log in and choose **Binary** matching. Add `https://books.example.com/opds/t/<your-token>` manually in OPDS.
- **Optional CrossPoint companion for KOReader** is separate from Spine Sync. It can upload clippings, bookmarks, page history and explicit Finished marks to Spine. Highlights without location data are stored as text only.

To avoid double reporting, turn off native progress sync when using Spine Sync and don’t upload the same reading sessions through both plugins.

**Upgrading to Spine Sync 0.5.3:** Update your Spine server first. Migration 17 adds optional bookmark edit timestamps. Then choose **Tools → Spine Sync → Check for plugin update** for the over-the-air (OTA) update and restart KOReader.

With auto-sync enabled, the plugin retries the latest offline page turn for the open book and at most one closed book per pass. A local network connection to Spine is enough. On wake, the plugin waits for connectivity without turning on Wi-Fi. You can close a book offline after marking it **Finished** or **On hold**. Status and annotation edits still sync, but position sync pauses until you switch back to **Reading**.

Enable KOReader’s reading statistics to collect page times. Automatic sync rechecks timers within the last 90 days. After upgrading, it may resend some timers once without double-counting them. In **Tools → Spine Sync**, choose **Upload full reading history** for older sessions, page times and explicit Finished or On hold marks, or **Upload saved highlights and bookmarks** for existing annotations. Review the destination account before confirming. Use **Book diagnostics and retry** to check individual books. If an upload stops with HTTP 401 or 403, check your credentials and permissions, run **Test connection**, then retry manually.

A confirmed history upload can also mark linked books as Read on Hardcover when your account is connected. KOReader supplies the last summary edit date, which can change when you rate or review a book.

#### Reading Log

Select a date in **Reading Log** to compare daily, weekly, monthly and yearly totals. Check streaks, personal records and reading time by device. **Currently reading** estimates time left once you’re past 5% and have at least five minutes of recorded sessions or page timers for that book.

Open a book’s **Sessions** tab in Spine to see timed page visits by day, pages per hour and seconds per page. Visits include rereads. Page timers are not added to the session total. When there are no timed visits for a book that day, the Reading Log can estimate pages from CrossPoint session progress and the book’s print page count. Overlapping advances count once.

#### Device dashboard

Open **Settings → Devices & sync → Your readers** and select **Refresh activity** to check last contact, successful syncs, accepted positions and recent rejections. Spine Sync sends its device ID. Spine groups requests without an ID by client, so one entry can represent several readers.

Expand **Recent EPUB downloads** to check HTTP status, byte ranges and preparation time for OPDS and KOReader transfers. Bytes and speeds measure server writes, possibly to a proxy, not delivery to your reader. Spine retains up to 32 recent device or client entries and 50 recent transfer records per account. The dashboard shows the latest 20 transfers.

Spine links standard and Picco hashes to the same book and keeps old file and filename hashes for existing downloads. Reading positions can vary by edition and layout. For unmatched books, link the synced progress under **Settings → Unlinked sideload progress**.

## Configuration

Spine loads configuration from an optional YAML file (`SPINE_CONFIG`) and overlays `SPINE_*` environment variables (highest precedence). See [`config.example.yaml`](config.example.yaml) and [`.env.example`](.env.example).

## Running with Docker Compose

### External PostgreSQL 18 (Recommended for Unraid / UnPlex)

Run `cp .env.example .env`, then edit `.env` **before starting Spine**. Set `SPINE_DATABASE_URL`, `SPINE_SECRET_KEY` (generate with `openssl rand -hex 32`), and `SPINE_PUBLIC_BASE_URL`. Clear both bootstrap values for web setup or replace them as described above. Keep `.env` private.

```bash
docker compose up -d
```

To build locally from source instead of pulling from GHCR:

```bash
docker compose up -d --build
```

### Local Development Database

Prepare `.env` as above, including a stable `SPINE_SECRET_KEY`. Enable the optional `local-db` profile to launch a local `postgres:18-alpine` container alongside Spine:

```bash
SPINE_DATABASE_URL="postgres://spine:spine@postgres:5432/spine?sslmode=disable" \
SPINE_AUTH_COOKIE_SECURE="false" \
docker compose --profile local-db up -d --build
```

## Development

On a clean checkout, build the frontend first with Node 24 and pnpm 10. Go embeds `web/dist` via `web/embed.go`, so repository-wide vet, tests, and builds require these untracked assets. The Dockerfile builds them automatically.

```bash
(cd web && pnpm install --frozen-lockfile && pnpm build)

go vet ./...
go test -race ./...
go build ./...
```

For integration tests, set `TEST_POSTGRES_URL` to an admin connection URI on a **disposable PostgreSQL 18 instance**, not your application database. The test role must be able to create and drop temporary databases. Without this variable the tests skip. CI supplies its own PostgreSQL 18 service and requires these tests to pass before publishing the image.

```bash
TEST_POSTGRES_URL="${TEST_POSTGRES_URL:?Set a disposable PostgreSQL 18 URL}" \
  go test -count=1 -tags=integration ./internal/integration/...
```
