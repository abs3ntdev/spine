-- Spine Sync plugin for KOReader
-- All-in-one sync: reading progress, bidirectional highlights & bookmarks,
-- reading sessions, shelf auto-sync, direct library browser, OPDS catalog
-- auto-registration, and background sweep.

local DataStorage = require("datastorage")
local InfoMessage = require("ui/widget/infomessage")
local LuaSettings = require("luasettings")
local MultiInputDialog = require("ui/widget/multiinputdialog")
local UIManager = require("ui/uimanager")
local WidgetContainer = require("ui/widget/container/widgetcontainer")
local logger = require("logger")
local util = require("util")
local _ = require("gettext")

local ok_confirm, ConfirmBox = pcall(require, "ui/widget/confirmbox")
if not ok_confirm then
    ConfirmBox = nil
end

local ok_spin, SpinWidget = pcall(require, "ui/widget/spinwidget")
if not ok_spin then
    SpinWidget = nil
end

local ok_event, Event = pcall(require, "ui/event")
if not ok_event then
    Event = nil
end

local ok_device, Device = pcall(require, "device")
if not ok_device then
    Device = nil
end

local ok_docsettings, DocSettings = pcall(require, "docsettings")
if not ok_docsettings then
    DocSettings = nil
end

local ok_net, NetworkMgr = pcall(require, "ui/network/manager")
if not ok_net then
    NetworkMgr = nil
end

local ok_http, http = pcall(require, "socket.http")
if not ok_http then
    http = nil
end

local ok_https, https = pcall(require, "ssl.https")
if not ok_https then
    https = nil
end

local ok_ltn12, ltn12 = pcall(require, "ltn12")
if not ok_ltn12 then
    ltn12 = nil
end

local ok_socketutil, socketutil = pcall(require, "socketutil")
if not ok_socketutil then
    socketutil = nil
end

local ok_lfs, lfs = pcall(require, "libs/libkoreader-lfs")
if not ok_lfs then
    ok_lfs, lfs = pcall(require, "lfs")
end
if not ok_lfs then
    lfs = nil
end

local ok_json, json = pcall(require, "json")
if not ok_json then
    ok_json, json = pcall(require, "rapidjson")
end
if not ok_json then
    ok_json, json = pcall(require, "dkjson")
end
if not ok_json then
    json = nil
end

local ok_rapidjson, rapidjson = pcall(require, "rapidjson")
if not ok_rapidjson then
    rapidjson = nil
end

local ok_sha2, sha2_mod = pcall(require, "ffi/sha2")
if not ok_sha2 or type(sha2_mod) ~= "table" then
    sha2_mod = nil
end

local ok_md5, md5_mod = pcall(require, "ffi/MD5")
if not ok_md5 then
    ok_md5, md5_mod = pcall(require, "md5")
end
if not ok_md5 then
    md5_mod = nil
end

local PLUGIN_VERSION = "0.5.3"
local PLUGIN_SOURCE_PATH = debug and debug.getinfo and debug.getinfo(1, "S") and debug.getinfo(1, "S").source or ""
local SESSION_GAP_SECONDS = 300 -- 5 minutes between consecutive page turns
local MIN_SESSION_SECONDS = 10
local MAX_SESSION_SPAN = 7 * 86400
local MAX_SESSIONS_PER_BATCH = 20
local MAX_SENT_SESSION_ENTRIES = 5000
local SESSION_LOOKBACK_DAYS = 90
local LEGACY_SENT_SESSION_RECHECK_SECONDS = 7 * 86400 -- 7 days
local LEGACY_SENT_TIMESTAMP_MIN = 1000000000 -- v0.4.2 stored Unix ended_at timestamps instead of seconds
local AUTO_SYNC_DEBOUNCE_SECONDS = 15
local CLOSE_SYNC_DEBOUNCE_SECONDS = 5
local NETWORK_SETTLE_DELAY_SECONDS = 2
local RESUME_CONNECTIVITY_CHECKS = 3
local SUSPEND_HTTP_TIMEOUT = 5
local MAX_IN_PROGRESS_BOOKS = 20
local MAX_WAKE_ANNOTATION_SYNCS = 2
local MAX_HASH_CACHE_ENTRIES = 500
local PROGRESS_DIFF_THRESHOLD = 0.002
local DEFAULT_SYNC_SHELF_SLUG = "kobo"
local ALL_BOOKS_SHELF_SLUG = "__all__"
local ALL_BOOKS_SYNC_PAGE_LIMIT = 100
local ALL_BOOKS_SYNC_MAX_PAGES = 50
local SHELF_SYNC_CONNECT_DEBOUNCE_SECONDS = 60
local SHELF_SYNC_RESUME_DEBOUNCE_SECONDS = 300
local DOWNLOAD_HTTP_TIMEOUT = 60
local BROWSER_PAGE_LIMIT = 50
local UPDATE_CHECK_INTERVAL_SECONDS = 86400
local PERIODIC_SYNC_DEFAULT_MODE = "pages"
local PERIODIC_SYNC_DEFAULT_PAGES = 10
local PERIODIC_SYNC_MIN_PAGES = 1
local PERIODIC_SYNC_MAX_PAGES = 200
local PERIODIC_IDLE_DELAY_SECONDS = 8
local PERIODIC_SYNC_COOLDOWN_SECONDS = 25

local VALID_PERIODIC_SYNC_MODES = {
    off = true,
    pages = true,
    chapter = true,
    both = true,
}

local function normalizePeriodicSyncMode(mode)
    if type(mode) == "string" and VALID_PERIODIC_SYNC_MODES[mode] then
        return mode
    end
    return PERIODIC_SYNC_DEFAULT_MODE
end

local function clampPeriodicSyncPages(n)
    local num = tonumber(n)
    if not num or num ~= num then
        return PERIODIC_SYNC_DEFAULT_PAGES
    end
    num = math.floor(num + 0.5)
    if num < PERIODIC_SYNC_MIN_PAGES then
        return PERIODIC_SYNC_MIN_PAGES
    end
    if num > PERIODIC_SYNC_MAX_PAGES then
        return PERIODIC_SYNC_MAX_PAGES
    end
    return num
end

local SpineSync = WidgetContainer:extend{
    name = "spine",
    is_doc_only = false,
}

local function trim(s)
    if type(s) ~= "string" then
        return ""
    end
    return (s:gsub("^%s+", ""):gsub("%s+$", ""))
end

local function normalizeServerURL(url)
    local cleaned = trim(url)
    cleaned = cleaned:gsub("/+$", "")
    return cleaned
end

local function isValidHTTPURL(url)
    if type(url) ~= "string" or url == "" then
        return false
    end
    return url:match("^https?://[^%s/]+") ~= nil
end

local function isAllBooksSyncTarget(slug)
    return type(slug) == "string" and trim(slug) == ALL_BOOKS_SHELF_SLUG
end

local function clampPercentage(v)
    local n = tonumber(v)
    if not n or n ~= n then
        return 0
    end
    if n > 1 and n <= 100 then
        n = n / 100
    end
    if n < 0 then
        return 0
    end
    if n > 1 then
        return 1
    end
    return n
end

local function isRegressionGuardTriggered(local_pct, remote_pct)
    return (remote_pct < 0.01) and (local_pct > 0.05)
end

local function positionsDiffer(prog_a, pct_a, prog_b, pct_b)
    local a_str = type(prog_a) == "string" and prog_a or ""
    local b_str = type(prog_b) == "string" and prog_b or ""
    if a_str ~= "" and b_str ~= "" and a_str ~= b_str then
        return true
    end
    local a_num = tonumber(pct_a)
    local b_num = tonumber(pct_b)
    if a_num ~= nil and b_num ~= nil then
        return math.abs(a_num - b_num) >= PROGRESS_DIFF_THRESHOLD
    end
    return a_str ~= b_str
end

local function md5Hex(str)
    str = tostring(str or "")
    if sha2_mod and type(sha2_mod.md5) == "function" then
        local digest = sha2_mod.md5(str)
        if type(digest) == "string" and #digest == 32 and digest:match("^[0-9a-fA-F]+$") then
            return digest:lower()
        end
    end
    if md5_mod then
        if type(md5_mod.sumhexa) == "function" then
            return md5_mod.sumhexa(str):lower()
        end
        if type(md5_mod.sum) == "function" then
            local digest = md5_mod.sum(str)
            if type(digest) == "string" then
                if #digest == 32 and digest:match("^[0-9a-fA-F]+$") then
                    return digest:lower()
                elseif #digest == 16 then
                    return (digest:gsub(".", function(c)
                        return string.format("%02x", string.byte(c))
                    end))
                end
            end
        end
    end
    error("MD5 module is unavailable")
end

local function asJSONArray(tbl)
    tbl = tbl or {}
    if rapidjson and type(rapidjson.array) == "function" then
        return rapidjson.array(tbl)
    end
    if json and type(json.array) == "function" then
        return json.array(tbl)
    end
    return setmetatable(tbl, { __jsontype = "array" })
end

local empty_array_supported = nil
local function jsonArrayOrNil(tbl)
    local arr = asJSONArray(tbl or {})
    if #arr > 0 then
        return arr
    end
    if empty_array_supported == nil and json and type(json.encode) == "function" then
        local ok, encoded = pcall(json.encode, asJSONArray({}))
        empty_array_supported = (ok and encoded == "[]")
    end
    if empty_array_supported then
        return arr
    end
    -- Fallback: omit empty array instead of sending "{}" to a Go slice field.
    return nil
end

local function getUtcOffsetMinutes(ts)
    ts = ts or os.time()
    local ok_z, z = pcall(os.date, "%z", ts)
    if ok_z and type(z) == "string" then
        local sign, hh, mm = z:match("^([+-])(%d%d)(%d%d)$")
        if sign and hh and mm then
            local mins = tonumber(hh) * 60 + tonumber(mm)
            if sign == "-" then
                mins = -mins
            end
            return mins
        end
    end
    local local_t = os.date("*t", ts)
    local utc_t = os.date("!*t", ts)
    if type(local_t) == "table" and type(utc_t) == "table" then
        local_t.isdst = false
        utc_t.isdst = false
        local diff = os.difftime(os.time(local_t), os.time(utc_t))
        return math.floor((diff / 60) + 0.5)
    end
    return 0
end

local function getFileStat(filepath)
    if type(filepath) ~= "string" or filepath == "" then
        return nil, nil
    end
    if lfs and type(lfs.attributes) == "function" then
        local ok, attr = pcall(lfs.attributes, filepath)
        if ok and type(attr) == "table" and attr.mode == "file" then
            return tonumber(attr.size) or 0, tonumber(attr.modification) or 0
        end
        return nil, nil
    end
    local f = io.open(filepath, "rb")
    if not f then
        return nil, nil
    end
    local size = f:seek("end") or 0
    f:close()
    return size, 0
end

local function loadOptionalModule(name)
    local ok, mod = pcall(require, name)
    if ok and mod then
        return mod
    end
    return nil
end

local function urlEncode(str)
    str = tostring(str or "")
    return (str:gsub("([^%w%-%._~])", function(c)
        return string.format("%%%02X", string.byte(c))
    end))
end

local function normalizeDirPath(path)
    local cleaned = trim(path)
    if cleaned == "" then
        return ""
    end
    cleaned = cleaned:gsub("\\", "/")
    if cleaned ~= "/" then
        cleaned = cleaned:gsub("/+$", "")
    end
    return cleaned
end

local function ensureDir(path)
    local dir = normalizeDirPath(path)
    if dir == "" then
        return false, "empty directory path"
    end
    if not lfs or type(lfs.attributes) ~= "function" or type(lfs.mkdir) ~= "function" then
        return false, "filesystem module unavailable"
    end
    local ok_attr, mode = pcall(lfs.attributes, dir, "mode")
    if ok_attr and mode == "directory" then
        return true, nil
    end

    local is_abs = dir:sub(1, 1) == "/"
    local current = is_abs and "" or nil
    for part in dir:gmatch("[^/]+") do
        if current == nil then
            current = part
        elseif current == "" then
            current = "/" .. part
        else
            current = current .. "/" .. part
        end

        local ok_m, cur_mode = pcall(lfs.attributes, current, "mode")
        if not ok_m or cur_mode == nil then
            local ok_mk, mk_res, mk_err = pcall(lfs.mkdir, current)
            if not ok_mk then
                return false, tostring(mk_res)
            end
            if not mk_res then
                local ok_re, re_mode = pcall(lfs.attributes, current, "mode")
                if not ok_re or re_mode ~= "directory" then
                    return false, tostring(mk_err or ("failed to create directory: " .. current))
                end
            end
        elseif cur_mode ~= "directory" then
            return false, "path exists and is not a directory: " .. current
        end
    end

    return true, nil
end

local function getBasename(filepath)
    if type(filepath) ~= "string" or filepath == "" then
        return ""
    end
    return (filepath:match("([^/\\]+)$") or filepath)
end

local function sanitizeFilename(name, fallback_id)
    local s = type(name) == "string" and name or ""
    -- Strip ASCII control characters and null bytes, and replace path separators
    -- and FAT32-invalid characters so server filenames cannot escape download_dir.
    s = s:gsub("[%z\001-\031\127]", "")
    s = s:gsub("%.%.", "")
    s = s:gsub("[/\\:%*%?\"<>|]", "_")
    s = s:gsub("_+", "_")
    s = s:gsub("%s+", " ")
    s = trim(s)
    s = s:gsub("^[%.%s_]+", "")
    s = s:gsub("[%.%s]+$", "")

    if s == "" or s:lower() == ".epub" or s:lower() == "epub" then
        local fb = type(fallback_id) == "string" and fallback_id or tostring(fallback_id or "")
        fb = fb:gsub("[^%w%-%._]", "_")
        fb = fb:gsub("^[%.%s_]+", "")
        fb = fb:gsub("[%.%s_]+$", "")
        if fb == "" then
            fb = "book"
        end
        s = fb
    end

    if not s:lower():match("%.epub$") then
        s = s .. ".epub"
    end

    local max_len = 180
    if #s > max_len then
        local stem = s:sub(1, #s - 5)
        stem = stem:sub(1, max_len - 5)
        stem = stem:gsub("[%.%s]+$", "")
        if stem == "" then
            stem = "book"
        end
        s = stem .. ".epub"
    end

    return s
end

local function formatFileSize(bytes)
    local n = tonumber(bytes)
    if not n or n <= 0 then
        return ""
    end
    if n >= 1048576 then
        return string.format("%.1f MB", n / 1048576)
    elseif n >= 1024 then
        return string.format("%.0f KB", n / 1024)
    end
    return string.format("%d B", math.floor(n))
end

local function getDefaultDownloadDir()
    if lfs and type(lfs.attributes) == "function" then
        local ok, mode = pcall(lfs.attributes, "/mnt/onboard", "mode")
        if ok and mode == "directory" then
            return "/mnt/onboard/Books/Spine"
        end
    end
    if DataStorage and type(DataStorage.getFullDataDir) == "function" then
        local ok, data_dir = pcall(DataStorage.getFullDataDir, DataStorage)
        if ok and type(data_dir) == "string" and data_dir ~= "" then
            return normalizeDirPath(data_dir) .. "/spine_books"
        end
    end
    return normalizeDirPath(DataStorage:getSettingsDir()) .. "/spine_books"
end

local FORBIDDEN_UPDATE_FILENAMES = {
    ["config.lua"] = true,
    ["spine_config.lua"] = true,
    ["spine_sync.lua"] = true,
    ["spine_sync_state.lua"] = true,
}

local function parseVersionSegments(v)
    local s = trim(tostring(v or "")):gsub("^[vV]", "")
    local segs = {}
    for part in s:gmatch("[^%.]+") do
        local num = tonumber(part:match("^(%d+)")) or 0
        table.insert(segs, num)
    end
    return segs
end

local function compareVersions(a, b)
    local sa = parseVersionSegments(a)
    local sb = parseVersionSegments(b)
    local len = math.max(#sa, #sb)
    for i = 1, len do
        local va = sa[i] or 0
        local vb = sb[i] or 0
        if va < vb then
            return -1
        elseif va > vb then
            return 1
        end
    end
    return 0
end

local function computeFileSHA256(path)
    if type(path) ~= "string" or path == "" then
        return nil
    end
    local ok_sha, sha2_mod = pcall(require, "ffi/sha2")
    if not ok_sha or type(sha2_mod) ~= "table" then
        return nil
    end
    local hash_fn = nil
    if type(sha2_mod.sha256) == "function" then
        hash_fn = sha2_mod.sha256
    elseif type(sha2_mod.hash256) == "function" then
        hash_fn = sha2_mod.hash256
    end
    if not hash_fn then
        return nil
    end
    local fh = io.open(path, "rb")
    if not fh then
        return nil
    end
    local contents = fh:read("*a")
    fh:close()
    if type(contents) ~= "string" then
        return nil
    end
    local ok_digest, digest = pcall(hash_fn, contents)
    if not ok_digest or type(digest) ~= "string" then
        return nil
    end
    if #digest == 64 and digest:match("^[0-9a-fA-F]+$") then
        return digest:lower()
    elseif #digest == 32 then
        return (digest:gsub(".", function(c)
            return string.format("%02x", string.byte(c))
        end))
    end
    return nil
end

local function isAllowedPluginUpdateFilename(name)
    if type(name) ~= "string" or name == "" then
        return false
    end
    if not name:match("^[A-Za-z0-9_%.%-]+$") then
        return false
    end
    if name == "." or name == ".." or name:find("..", 1, true) then
        return false
    end
    local lower = name:lower()
    if FORBIDDEN_UPDATE_FILENAMES[lower] then
        return false
    end
    if lower:match("%.update%.tmp$") or lower:match("%.bak$") then
        return false
    end
    return true
end

local function copyFile(src, dst)
    local in_fh, in_err = io.open(src, "rb")
    if not in_fh then
        return false, tostring(in_err or "failed to open source file")
    end
    local out_fh, out_err = io.open(dst, "wb")
    if not out_fh then
        in_fh:close()
        return false, tostring(out_err or "failed to open destination file")
    end
    while true do
        local chunk = in_fh:read(65536)
        if not chunk then
            break
        end
        local ok_write, write_err = out_fh:write(chunk)
        if not ok_write then
            in_fh:close()
            out_fh:close()
            pcall(os.remove, dst)
            return false, tostring(write_err or "write failed")
        end
    end
    in_fh:close()
    local ok_close, close_err = out_fh:close()
    if ok_close == false then
        pcall(os.remove, dst)
        return false, tostring(close_err or "close failed")
    end
    return true, nil
end

SpineSync.compareVersions = compareVersions
SpineSync.computeFileSHA256 = computeFileSHA256
SpineSync.isAllowedPluginUpdateFilename = isAllowedPluginUpdateFilename
SpineSync.ALL_BOOKS_SHELF_SLUG = ALL_BOOKS_SHELF_SLUG
SpineSync.isAllBooksSyncTarget = isAllBooksSyncTarget

function SpineSync:getPluginDir()
    if type(self._plugin_dir_override) == "string" and trim(self._plugin_dir_override) ~= "" then
        return normalizeDirPath(self._plugin_dir_override)
    end
    if type(self.path) == "string" and trim(self.path) ~= "" then
        return normalizeDirPath(self.path)
    end
    if type(PLUGIN_SOURCE_PATH) == "string" and PLUGIN_SOURCE_PATH ~= "" then
        local src = PLUGIN_SOURCE_PATH:gsub("^@", "")
        local dir = src:match("^(.+)/main%.lua$") or src:match("^(.+)/[^/]+$")
        if dir and trim(dir) ~= "" then
            return normalizeDirPath(dir)
        end
    end
    if DataStorage and type(DataStorage.getFullDataDir) == "function" then
        local ok, data_dir = pcall(DataStorage.getFullDataDir, DataStorage)
        if ok and type(data_dir) == "string" and trim(data_dir) ~= "" then
            return normalizeDirPath(data_dir) .. "/plugins/spine.koplugin"
        end
    end
    return normalizeDirPath(DataStorage:getSettingsDir()) .. "/plugins/spine.koplugin"
end

local function loadBundledConfig(self)
    local dir = self:getPluginDir()
    if not dir then
        return nil
    end
    local cfg_path = dir .. "/spine_config.lua"
    local f = io.open(cfg_path, "r")
    if not f then
        return nil
    end
    f:close()

    local chunk, load_err = loadfile(cfg_path)
    if not chunk then
        logger.warn("SpineSync: failed to load spine_config.lua:", load_err)
        return nil
    end
    if type(setfenv) == "function" then
        setfenv(chunk, {})
    end
    local ok, data = pcall(chunk)
    if not ok or type(data) ~= "table" then
        logger.warn("SpineSync: invalid spine_config.lua:", data)
        return nil
    end
    return data
end

local function openSQLite()
    local ok, mod = pcall(require, "lua-ljsqlite3/init")
    if ok and mod then
        return mod
    end
    ok, mod = pcall(require, "ljsqlite3")
    if ok and mod then
        return mod
    end
    return nil
end

local function isHighlightItem(item)
    if type(item) ~= "table" then
        return false
    end
    return type(item.drawer) == "string"
        and item.drawer ~= ""
        and type(item.pos0) == "string"
        and item.pos0 ~= ""
        and type(item.pos1) == "string"
        and item.pos1 ~= ""
end

local function getBookmarkPos(item)
    if type(item) ~= "table" then
        return nil
    end
    if type(item.drawer) == "string" and item.drawer ~= "" and not item.is_bookmark then
        return nil
    end
    if type(item.pos0) == "string" and item.pos0 ~= "" then
        return item.pos0
    end
    if type(item.page) == "string" and item.page ~= "" then
        return item.page
    end
    return nil
end

local function annotationKeyForItem(item)
    if type(item._spine_key) == "string" and item._spine_key ~= "" then
        return item._spine_key
    end
    local dt = type(item.datetime) == "string" and item.datetime or ""
    local pos0 = type(item.pos0) == "string" and item.pos0 or ""
    return md5Hex(dt .. "|" .. pos0)
end

local function bookmarkKeyForItem(item, pos)
    if type(item._spine_key) == "string" and item._spine_key ~= "" then
        return item._spine_key
    end
    local dt = type(item.datetime) == "string" and item.datetime or ""
    return md5Hex(dt .. "|" .. (pos or ""))
end

local function uniqueKeys(list)
    local seen = {}
    local out = {}
    if type(list) == "table" then
        for _, v in ipairs(list) do
            if type(v) == "string" and v ~= "" and not seen[v] then
                seen[v] = true
                table.insert(out, v)
            end
        end
    end
    return out
end

function SpineSync:activateAccount()
    local identity = self:getServerURL() .. "\n" .. self:getUsername()
    local ok, digest = pcall(md5Hex, identity)
    local scope = ok and digest or identity
    if self.scope == scope and self.state:readSetting("active_account") == scope then return end
    if self.scope then
        self:persistPendingPageTurn()
        self:cancelScheduledTasks()
    end
    self.scope = scope
    self._account_token = {}
    self._blocked_stats = {}
    -- Only the original account can inherit pre-upgrade progress and sessions.
    -- Never migrate global deletion keys: they don't identify a sidecar.
    local first = self.state:readSetting("first_account")
    local previous = self.state:readSetting("active_account")
    if self:isConfigured() and previous ~= scope then
        if previous then
            -- KOReader statistics are device-wide and have no owner column.
            self.state:saveSetting("session_start", math.max(os.time() + 1, tonumber(self.state:readSetting("session_start")) or 0))
            self:markStatisticsBoundary()
        end
        first = first or scope
        self.state:saveSetting("first_account", first)
        self.state:saveSetting("active_account", scope)
        self.state:saveSetting((first == scope and "" or scope .. ":") .. "session_scan", false)
        self.state:flush()
    end
    self.state_prefix = first == scope and "" or scope .. ":"
    self._last_auto_sync_ts = 0
    self._last_sweep_ts = 0
    self._last_shelf_sync_ts = 0
    self._last_sync_by_doc = {}
    self._last_pull_by_doc = {}
    self._progress_prompt = nil
    self._dirty_progress_by_doc = {}
    self._last_observed_by_doc = {}
    self._last_page_turn_by_doc = {}
    self._periodic_pages_since_sync = {}
    self._last_chapter_by_doc = {}
    self._last_periodic_push_ts = {}
end

function SpineSync:init()
    self._sync_in_progress = false
    self._shelf_sync_in_progress = false
    self._update_in_progress = false
    self._applying_remote_jump = false
    self._pending_net_task = nil
    self._suspended = false
    self._pending_periodic_task = nil
    self._periodic_push_scheduled = false
    self._browser_menus = {}

    self:loadSettings()
    self:activateAccount()
    self:registerOpdsCatalog(false)

    if self.ui and self.ui.menu then
        self.ui.menu:registerToMainMenu(self)
    end
end

function SpineSync:loadSettings()
    local settings_dir = DataStorage:getSettingsDir()
    self.settings = LuaSettings:open(settings_dir .. "/spine_sync.lua")
    self.state = LuaSettings:open(settings_dir .. "/spine_sync_state.lua")

    local bundled = loadBundledConfig(self)
    local dirty = false

    if bundled then
        local current_url = trim(self.settings:readSetting("server_url"))
        if current_url == "" and type(bundled.server_url) == "string" and trim(bundled.server_url) ~= "" then
            self.settings:saveSetting("server_url", normalizeServerURL(bundled.server_url))
            dirty = true
        end

        if type(bundled.opds_url) == "string" and trim(bundled.opds_url) ~= "" then
            local bundled_opds = trim(bundled.opds_url)
            local current_opds = trim(self.settings:readSetting("opds_url"))
            local prev_bundled_opds = trim(self.settings:readSetting("bundled_opds_url"))
            if current_opds == "" or (prev_bundled_opds ~= "" and prev_bundled_opds ~= bundled_opds) then
                self.settings:saveSetting("opds_url", bundled_opds)
                dirty = true
            end
            if prev_bundled_opds ~= bundled_opds then
                self.settings:saveSetting("bundled_opds_url", bundled_opds)
                dirty = true
            end
        end

        local current_user = trim(self.settings:readSetting("username"))
        if current_user == "" and type(bundled.username) == "string" and trim(bundled.username) ~= "" then
            self.settings:saveSetting("username", trim(bundled.username))
            dirty = true
        end

        local current_key = trim(self.settings:readSetting("auth_key"))
        if current_key == "" and self:getServerURL() == normalizeServerURL(bundled.server_url)
            and self:getUsername() == trim(bundled.username)
            and type(bundled.password) == "string" and bundled.password ~= "" then
            local ok_hash, hashed = pcall(md5Hex, bundled.password)
            if ok_hash and hashed then
                self.settings:saveSetting("auth_key", hashed)
                dirty = true
            end
        end
    end

    if self.settings:readSetting("auto_sync") == nil then
        self.settings:saveSetting("auto_sync", true)
        dirty = true
    end

    local saved_periodic_mode = self.settings:readSetting("periodic_sync_mode")
    local normalized_periodic_mode = normalizePeriodicSyncMode(saved_periodic_mode)
    if saved_periodic_mode ~= normalized_periodic_mode then
        self.settings:saveSetting("periodic_sync_mode", normalized_periodic_mode)
        dirty = true
    end

    local saved_periodic_pages = self.settings:readSetting("periodic_sync_pages")
    local normalized_periodic_pages = clampPeriodicSyncPages(saved_periodic_pages)
    if saved_periodic_pages ~= normalized_periodic_pages then
        self.settings:saveSetting("periodic_sync_pages", normalized_periodic_pages)
        dirty = true
    end

    if self.settings:readSetting("enable_wifi_on_sleep") == nil then
        self.settings:saveSetting("enable_wifi_on_sleep", false)
        dirty = true
    end

    if self.settings:readSetting("auto_apply_progress") == nil then
        self.settings:saveSetting("auto_apply_progress", true)
        dirty = true
    end

    if trim(self.settings:readSetting("download_dir") or "") == "" then
        self.settings:saveSetting("download_dir", getDefaultDownloadDir())
        dirty = true
    end

    if self.settings:readSetting("sync_shelf_slug") == nil then
        self.settings:saveSetting("sync_shelf_slug", DEFAULT_SYNC_SHELF_SLUG)
        dirty = true
    end

    if self.settings:readSetting("auto_sync_shelf") == nil then
        self.settings:saveSetting("auto_sync_shelf", true)
        dirty = true
    end

    if dirty then
        self.settings:flush()
    end
end

function SpineSync:getServerURL()
    return normalizeServerURL(self.settings and self.settings:readSetting("server_url") or "")
end

function SpineSync:getOpdsURL()
    return trim(self.settings and self.settings:readSetting("opds_url") or "")
end

function SpineSync:getUsername()
    return trim(self.settings and self.settings:readSetting("username") or "")
end

function SpineSync:getAuthKey()
    return trim(self.settings and self.settings:readSetting("auth_key") or "")
end

function SpineSync:isAutoSyncEnabled()
    if not self.settings then
        return true
    end
    local val = self.settings:readSetting("auto_sync")
    return val == nil or val == true
end

function SpineSync:setAutoSyncEnabled(enabled)
    local next_val = enabled == true
    if self.settings then
        self.settings:saveSetting("auto_sync", next_val)
        self.settings:flush()
    end
    if not next_val then
        self:cancelPeriodicTask()
        self._periodic_pages_since_sync = {}
    end
    return next_val
end

function SpineSync:getPeriodicSyncMode()
    if not self.settings then
        return PERIODIC_SYNC_DEFAULT_MODE
    end
    return normalizePeriodicSyncMode(self.settings:readSetting("periodic_sync_mode"))
end

function SpineSync:setPeriodicSyncMode(mode)
    local normalized = normalizePeriodicSyncMode(mode)
    if self.settings then
        self.settings:saveSetting("periodic_sync_mode", normalized)
        self.settings:flush()
    end
    if normalized == "off" then
        self:cancelPeriodicTask()
        self._periodic_pages_since_sync = {}
    end
    return normalized
end

function SpineSync:getPeriodicSyncPages()
    if not self.settings then
        return PERIODIC_SYNC_DEFAULT_PAGES
    end
    return clampPeriodicSyncPages(self.settings:readSetting("periodic_sync_pages"))
end

function SpineSync:setPeriodicSyncPages(n)
    local clamped = clampPeriodicSyncPages(n)
    if self.settings then
        self.settings:saveSetting("periodic_sync_pages", clamped)
        self.settings:flush()
    end
    return clamped
end

function SpineSync:getPeriodicSyncSummary(compact)
    local mode = self:getPeriodicSyncMode()
    local pages = self:getPeriodicSyncPages()
    if mode == "off" then
        return _("Off")
    elseif mode == "chapter" then
        return _("Every chapter")
    elseif mode == "both" then
        if compact then
            return string.format(_("Every %dp / chapter"), pages)
        end
        if pages == 1 then
            return _("Every 1 page or chapter")
        end
        return string.format(_("Every %d pages or chapter"), pages)
    end
    if pages == 1 then
        return _("Every 1 page")
    end
    return string.format(_("Every %d pages"), pages)
end

local function canToggleWifi()
    return Device and type(Device.hasSeamlessWifiToggle) == "function" and Device:hasSeamlessWifiToggle()
        and not (Device.isAndroid and Device:isAndroid())
        and NetworkMgr and type(NetworkMgr.isWifiOn) == "function"
        and type(NetworkMgr.enableWifi) == "function" and type(NetworkMgr.disableWifi) == "function"
end

function SpineSync:isEnableWifiOnSleepEnabled()
    return self.settings and self.settings:readSetting("enable_wifi_on_sleep") == true and canToggleWifi()
end

function SpineSync:isAutoApplyProgressEnabled()
    if not self.settings then
        return true
    end
    local val = self.settings:readSetting("auto_apply_progress")
    return val == nil or val == true
end

function SpineSync:getDownloadDir()
    local configured = normalizeDirPath(self.settings and self.settings:readSetting("download_dir") or "")
    if configured ~= "" then
        return configured
    end
    return getDefaultDownloadDir()
end

function SpineSync:getSyncShelfSlug()
    local slug = trim(self.settings and self.settings:readSetting("sync_shelf_slug") or "")
    if slug ~= "" then
        return slug
    end
    return DEFAULT_SYNC_SHELF_SLUG
end

function SpineSync:getSyncShelfDisplayLabel()
    local slug = self:getSyncShelfSlug()
    if isAllBooksSyncTarget(slug) then
        return _("All Books")
    end
    local label = trim(self.settings and self.settings:readSetting("sync_shelf_label") or "")
    if label ~= "" then
        return label
    end
    return slug
end

function SpineSync:isAutoSyncShelfEnabled()
    if not self.settings then
        return true
    end
    local val = self.settings:readSetting("auto_sync_shelf")
    return val == nil or val == true
end

function SpineSync:isConfigured()
    return isValidHTTPURL(self:getServerURL())
        and self:getUsername() ~= ""
        and self:getAuthKey() ~= ""
end

function SpineSync:getDeviceModel()
    if Device and type(Device.model) == "string" and Device.model ~= "" then
        return Device.model
    end
    return "KOReader"
end

local function validDeviceID(id)
    return type(id) == "string" and trim(id) ~= "" and #id <= 128 and not id:find("%c")
end

function SpineSync:getDeviceID()
    local local_id = self.settings and self.settings:readSetting("device_id")
    if validDeviceID(local_id) then
        return local_id
    end
    if G_reader_settings and type(G_reader_settings.readSetting) == "function" then
        local global_id = G_reader_settings:readSetting("device_id")
        if validDeviceID(global_id) then
            if self.settings then
                self.settings:saveSetting("device_id", global_id)
                self.settings:flush()
            end
            return global_id
        end
    end
    local seed = string.format("%d:%f:%s", os.time(), math.random(), tostring({}))
    local ok_hash, generated = pcall(md5Hex, seed)
    local device_id = (ok_hash and generated) or ("ko-" .. tostring(os.time()))
    if self.settings then
        self.settings:saveSetting("device_id", device_id)
        self.settings:flush()
    end
    return device_id
end

-- Restore live settings on failure so an unrelated flush can't commit a retry.
-- DocSettings returns a directory; for a void LuaSettings flush check the file.
local function persistSettings(ds, changes, verify)
    local previous = {}
    for k in pairs(changes) do previous[k] = ds:readSetting(k) end
    local ok, saved = pcall(function()
        for k, v in pairs(changes) do
            if ds:saveSetting(k, v) == false then return false end
        end
        local result = ds:flush()
        if result == nil and verify then return verify() end
        return result
    end)
    if ok and saved then return true end
    for k in pairs(changes) do
        if previous[k] == nil and ds.delSetting then
            ds:delSetting(k)
        else
            ds:saveSetting(k, previous[k])
        end
    end
    return false
end

-- Mirror plugins/opds.koplugin/main.lua only for first run before the OPDS
-- module is available. An explicit empty list means the user removed them.
local function defaultOpdsServers()
    return {
        { title = "Project Gutenberg", url = "https://m.gutenberg.org/ebooks.opds/?format=opds" },
        { title = "Standard Ebooks", url = "https://standardebooks.org/feeds/opds" },
        { title = "ManyBooks", url = "http://manybooks.net/opds/index.php" },
        { title = "Internet Archive", url = "https://bookserver.archive.org/" },
        { title = "Fireside Folio", url = "https://firesidefolio.com/opds/catalog/v2" },
        { title = "textos.info (Spanish)", url = "https://www.textos.info/catalogo.atom" },
        { title = "Gallica (French)", url = "https://gallica.bnf.fr/opds" },
    }
end

local function registerCatalog(self, force)
    local opds_url = self:getOpdsURL()
    if opds_url == "" and force then
        local srv = self:getServerURL()
        if isValidHTTPURL(srv) then
            opds_url = srv .. "/opds"
        end
    end
    if not isValidHTTPURL(opds_url) then
        return false, "no_opds_url"
    end

    local dir = DataStorage:getSettingsDir()
    local path = dir .. "/opds.lua"
    local opds = self.ui and self.ui.opds
    if opds and opds.loadSettings then opds:loadSettings() end
    local settings = opds and opds.settings or LuaSettings:open(path)
    local servers = opds and opds.servers or settings:readSetting("servers")
    if servers == nil then servers = opds and opds.default_servers or defaultOpdsServers() end
    if type(servers) ~= "table" then return false, "invalid_servers" end

    local index
    for i, entry in ipairs(servers) do
        if entry.title == "Spine" then
            index = i
            break
        end
    end
    if not force and index and servers[index].url == opds_url
        and self.settings:readSetting("opds_registered_url") == opds_url then
        return false, "already_registered"
    end

    -- Don't mutate the shared default list or publish a failed write to the browser.
    local staged = {}
    for i, entry in ipairs(servers) do
        staged[i] = {}
        for k, v in pairs(entry) do staged[i][k] = v end
    end
    local slot = index or #staged + 1
    staged[slot] = staged[slot] or { title = "Spine" }
    staged[slot].url = opds_url
    if not persistSettings(settings, { servers = staged }, function()
        local saved = LuaSettings:open(path):readSetting("servers")
        return saved and saved[slot] and saved[slot].title == "Spine" and saved[slot].url == opds_url
    end) then return false, "opds_save_failed" end

    if opds then
        opds.servers = staged
        local browser = opds.opds_browser
        if browser then
            browser.servers = staged
            if browser.paths and #browser.paths == 0 and browser.genItemTableFromRoot and browser.switchItemTable then
                browser:switchItemTable(nil, browser:genItemTableFromRoot(), -1)
            end
        end
    end
    local changes = { opds_url = opds_url, opds_registered_url = opds_url }
    if not persistSettings(self.settings, changes, function()
        local saved = LuaSettings:open(dir .. "/spine_sync.lua")
        return saved:readSetting("opds_registered_url") == opds_url and saved:readSetting("opds_url") == opds_url
    end) then return false, "marker_save_failed" end
    return true, index and "updated" or "added"
end

function SpineSync:registerOpdsCatalog(force)
    local ok, registered, status = pcall(registerCatalog, self, force)
    if not ok then
        logger.warn("SpineSync: could not access OPDS settings:", registered)
        return false, "opds_settings_error"
    end
    return registered, status
end

function SpineSync:manualRegisterOpdsCatalog()
    local ok, status = self:registerOpdsCatalog(true)
    if ok then
        local msg = status == "updated"
            and _("Updated Spine OPDS catalog in KOReader.")
            or _("Added Spine OPDS catalog to KOReader.")
        UIManager:show(InfoMessage:new{
            text = msg,
            timeout = 3,
        })
    elseif status == "no_opds_url" then
        UIManager:show(InfoMessage:new{
            text = _("Configure your Spine Server URL or OPDS URL first."),
            timeout = 4,
        })
    else
        UIManager:show(InfoMessage:new{
            text = _("Could not update KOReader OPDS settings."),
            timeout = 4,
        })
    end
end

function SpineSync:hasActiveDocument()
    return self.ui ~= nil and self.ui.document ~= nil and type(self.ui.document.file) == "string"
end

function SpineSync:getDocumentHash()
    if not self:hasActiveDocument() then
        return nil
    end
    if self.ui.doc_settings and type(self.ui.doc_settings.readSetting) == "function" then
        local saved = self.ui.doc_settings:readSetting("partial_md5_checksum")
        if type(saved) == "string" and saved:match("^[0-9a-fA-F]+$") and #saved == 32 then
            return saved:lower()
        end
    end
    if util and type(util.partialMD5) == "function" then
        local ok, digest = pcall(util.partialMD5, self.ui.document.file)
        if ok and type(digest) == "string" and digest:match("^[0-9a-fA-F]+$") and #digest == 32 then
            return digest:lower()
        end
    end
    return nil
end

function SpineSync:getDocumentMetadata()
    if not self:hasActiveDocument() then
        return nil
    end
    local props = nil
    if type(self.ui.doc_props) == "table" then
        props = self.ui.doc_props
    elseif type(self.ui.document.getProps) == "function" then
        local ok, p = pcall(self.ui.document.getProps, self.ui.document)
        if ok and type(p) == "table" then
            props = p
        end
    end
    if not props and self.ui.doc_settings and type(self.ui.doc_settings.readSetting) == "function" then
        local saved = self.ui.doc_settings:readSetting("doc_props")
        if type(saved) == "table" then
            props = saved
        end
    end
    if type(props) ~= "table" then
        return nil
    end
    local title = trim(props.title or "")
    local authors = trim(props.authors or "")
    if title == "" and authors == "" then
        return nil
    end
    local meta = {}
    if title ~= "" then
        meta.title = title
    end
    if authors ~= "" then
        meta.authors = authors
    end
    return meta
end

function SpineSync:getCurrentProgress()
    if not self:hasActiveDocument() then
        return nil, 0
    end
    local doc = self.ui.document
    local has_pages = type(doc.info) == "table" and doc.info.has_pages == true
    local progress = nil
    local pct = nil

    if not has_pages and type(doc.getXPointer) == "function" then
        local ok_xp, xp = pcall(doc.getXPointer, doc)
        if ok_xp and type(xp) == "string" and xp ~= "" then
            progress = xp
        end
    end

    if not progress then
        if self.ui.view and type(self.ui.view.state) == "table" and self.ui.view.state.page ~= nil then
            progress = tostring(self.ui.view.state.page)
        elseif type(self.ui.getCurrentPage) == "function" then
            local ok_pg, pg = pcall(self.ui.getCurrentPage, self.ui)
            if ok_pg and pg ~= nil then
                progress = tostring(pg)
            end
        elseif self.ui.doc_settings and type(self.ui.doc_settings.readSetting) == "function" then
            local last_xp = self.ui.doc_settings:readSetting("last_xpointer")
            if type(last_xp) == "string" and last_xp ~= "" then
                progress = last_xp
            else
                local last_pg = self.ui.doc_settings:readSetting("last_page")
                if last_pg ~= nil then
                    progress = tostring(last_pg)
                end
            end
        end
    end

    local total_pages = nil
    if type(doc.getPageCount) == "function" then
        local ok_pc, pc = pcall(doc.getPageCount, doc)
        if ok_pc and tonumber(pc) and tonumber(pc) > 0 then
            total_pages = tonumber(pc)
        end
    end

    if total_pages then
        if not has_pages and type(progress) == "string" and type(doc.getPageFromXPointer) == "function" then
            local ok_p, p = pcall(doc.getPageFromXPointer, doc, progress)
            if ok_p and tonumber(p) then
                pct = tonumber(p) / total_pages
            end
        end
        if pct == nil and type(self.ui.getCurrentPage) == "function" then
            local ok_p, p = pcall(self.ui.getCurrentPage, self.ui)
            if ok_p and tonumber(p) then
                pct = tonumber(p) / total_pages
            end
        end
        if pct == nil and self.ui.view and type(self.ui.view.state) == "table" and tonumber(self.ui.view.state.page) then
            pct = tonumber(self.ui.view.state.page) / total_pages
        end
    end

    if pct == nil and type(doc.getCurrentPercent) == "function" then
        local ok_cp, cp = pcall(doc.getCurrentPercent, doc)
        if ok_cp and tonumber(cp) then
            pct = tonumber(cp)
        end
    end

    if pct == nil and self.ui.doc_settings and type(self.ui.doc_settings.readSetting) == "function" then
        local saved_pct = self.ui.doc_settings:readSetting("percent_finished")
        if tonumber(saved_pct) then
            pct = tonumber(saved_pct)
        end
    end

    return progress, clampPercentage(pct or 0)
end

function SpineSync:getCurrentPageNumber(progress)
    if not self.ui then
        return nil
    end
    if type(self.ui.getCurrentPage) == "function" then
        local ok_p, p = pcall(self.ui.getCurrentPage, self.ui)
        if ok_p and tonumber(p) then
            return tonumber(p)
        end
    end
    if self.ui.view and type(self.ui.view.state) == "table" and tonumber(self.ui.view.state.page) then
        return tonumber(self.ui.view.state.page)
    end
    if type(progress) == "string" and progress ~= ""
        and self.ui.document and type(self.ui.document.getPageFromXPointer) == "function"
    then
        local ok_p, p = pcall(self.ui.document.getPageFromXPointer, self.ui.document, progress)
        if ok_p and tonumber(p) then
            return tonumber(p)
        end
    end
    return nil
end

function SpineSync:getCurrentChapterKey(pageno, progress)
    if self.ui and self.ui.toc and type(self.ui.toc.getTocTitleByPage) == "function" and pageno ~= nil then
        local ok_toc, title = pcall(self.ui.toc.getTocTitleByPage, self.ui.toc, pageno)
        if ok_toc and type(title) == "string" then
            local cleaned = trim(title)
            if cleaned ~= "" then
                return cleaned
            end
        end
    end
    if type(progress) == "string" and progress ~= "" then
        local seg = progress:match("^(/body/DocFragment%[%d+%])")
        if seg and seg ~= "" then
            return seg
        end
    end
    return nil
end

function SpineSync:isOnline()
    -- A local Spine server does not require public DNS or Internet access.
    if not NetworkMgr then return true end
    local check = NetworkMgr.isConnected
    if type(check) ~= "function" then check = NetworkMgr.isOnline end
    if type(check) ~= "function" then return true end
    local ok, connected = pcall(check, NetworkMgr)
    return ok and connected == true
end

local function requestHeaders(self, url, accept)
    local headers = { ["Accept"] = accept, ["User-Agent"] = "SpineSync-KOReader/" .. PLUGIN_VERSION }
    -- Match the configured base (including any reverse proxy path) at a
    -- slash boundary. Never forward credentials or device IDs on redirects.
    local base = self:getServerURL()
    if self:isConfigured() and (url == base or url:sub(1, #base + 1) == base .. "/") then
        headers["x-auth-user"] = self:getUsername()
        headers["x-auth-key"] = self:getAuthKey()
        local device = self:getDeviceID()
        if validDeviceID(device) then headers["X-Spine-Device-ID"] = device end
    end
    return headers
end

function SpineSync:httpRequest(method, url, payload, timeout_secs)
    if not ltn12 or not json then
        return nil, nil, "HTTP/JSON modules unavailable"
    end
    local is_https = url:match("^https://") ~= nil
    local transport = is_https and https or http
    if not transport or type(transport.request) ~= "function" then
        return nil, nil, is_https and "HTTPS module unavailable" or "HTTP module unavailable"
    end

    local body_str = nil
    if payload ~= nil then
        local ok_enc, encoded = pcall(json.encode, payload)
        if not ok_enc or type(encoded) ~= "string" then
            return nil, nil, "Failed to encode JSON payload"
        end
        -- Some KOReader JSON encoders ignore array metatables on empty tables.
        if payload.summary and payload.pages and #payload.pages == 0 then
            encoded = encoded:gsub('("pages"%s*:%s*){%s*}', '%1[]', 1)
        end
        body_str = encoded
    end

    local headers = requestHeaders(self, url, "application/json")
    local source = nil
    if body_str ~= nil then
        headers["Content-Type"] = "application/json"
        headers["Content-Length"] = tostring(#body_str)
        source = ltn12.source.string(body_str)
    end

    local sink_buf = {}
    local timeout = timeout_secs or 15
    local prev_timeout = transport.TIMEOUT
    transport.TIMEOUT = timeout

    if socketutil and type(socketutil.set_timeout) == "function" then
        pcall(socketutil.set_timeout, socketutil, timeout, timeout + 5)
    end

    local ok_req, result, status_code = pcall(transport.request, {
        url = url,
        redirect = false,
        method = method,
        headers = headers,
        source = source,
        sink = ltn12.sink.table(sink_buf),
    })

    if socketutil and type(socketutil.reset_timeout) == "function" then
        pcall(socketutil.reset_timeout, socketutil)
    end
    transport.TIMEOUT = prev_timeout

    if not ok_req then
        return nil, nil, tostring(result)
    end
    if not result or type(status_code) ~= "number" then
        return nil, nil, tostring(status_code or "network error")
    end

    local resp_body = table.concat(sink_buf)
    local decoded = nil
    if resp_body ~= "" then
        local ok_dec, parsed = pcall(json.decode, resp_body)
        if ok_dec and type(parsed) == "table" then
            decoded = parsed
        end
    end

    return status_code, decoded, nil
end

function SpineSync:httpDownloadFile(url, dest_part_path, timeout_secs)
    if not ltn12 or type(ltn12.sink) ~= "table" or type(ltn12.sink.file) ~= "function" then
        return nil, "HTTP streaming module unavailable"
    end
    local is_https = url:match("^https://") ~= nil
    local transport = is_https and https or http
    if not transport or type(transport.request) ~= "function" then
        return nil, is_https and "HTTPS module unavailable" or "HTTP module unavailable"
    end

    local fh, open_err = io.open(dest_part_path, "wb")
    if not fh then
        return nil, "Failed to open download file: " .. tostring(open_err)
    end

    local headers = requestHeaders(self, url, "application/epub+zip, application/octet-stream, */*")

    local timeout = timeout_secs or DOWNLOAD_HTTP_TIMEOUT
    local prev_timeout = transport.TIMEOUT
    transport.TIMEOUT = timeout

    if socketutil then
        if timeout_secs == nil and type(socketutil.set_large_timeout) == "function" then
            pcall(socketutil.set_large_timeout, socketutil)
        elseif type(socketutil.set_timeout) == "function" then
            pcall(socketutil.set_timeout, socketutil, timeout, timeout + 10)
        end
    end

    local ok_req, result, status_code = pcall(transport.request, {
        url = url,
        redirect = false,
        method = "GET",
        headers = headers,
        sink = ltn12.sink.file(fh),
    })

    -- ltn12.sink.file closes fh on normal completion; close defensively on error paths.
    pcall(fh.close, fh)

    if socketutil and type(socketutil.reset_timeout) == "function" then
        pcall(socketutil.reset_timeout, socketutil)
    end
    transport.TIMEOUT = prev_timeout

    if not ok_req then
        pcall(os.remove, dest_part_path)
        return nil, tostring(result)
    end
    if not result or type(status_code) ~= "number" then
        pcall(os.remove, dest_part_path)
        return nil, tostring(status_code or "network error")
    end
    if status_code ~= 200 then
        pcall(os.remove, dest_part_path)
        return status_code, "Download failed (HTTP " .. tostring(status_code) .. ")"
    end

    local size = getFileStat(dest_part_path)
    if not size or size <= 0 then
        pcall(os.remove, dest_part_path)
        return status_code, "Downloaded file is empty"
    end

    return status_code, nil
end

function SpineSync:addToMainMenu(menu_items)
    menu_items.spine_sync = {
        text = _("Spine Sync"),
        sorting_hint = "tools",
        sub_item_table_func = function()
            return self:buildMenuItems()
        end,
    }
end

function SpineSync:buildMenuItems()
    local function getSyncActionText()
        if isAllBooksSyncTarget(self:getSyncShelfSlug()) then
            return _("Sync all books to Kobo now")
        end
        return string.format(_("Sync shelf to Kobo now (%s)"), self:getSyncShelfDisplayLabel())
    end
    local function getChooseShelfText()
        if isAllBooksSyncTarget(self:getSyncShelfSlug()) then
            return _("Choose sync shelf (All Books)")
        end
        return string.format(_("Choose sync shelf (%s)"), self:getSyncShelfDisplayLabel())
    end
    local function getPeriodicSyncMenuText()
        return string.format(_("Periodic sync while reading: %s"), self:getPeriodicSyncSummary(true))
    end
    local function getPeriodicPagesOptionText()
        local pages = self:getPeriodicSyncPages()
        if pages == 1 then
            return _("Every 1 page")
        end
        return string.format(_("Every %d pages"), pages)
    end
    local function getPeriodicBothOptionText()
        local pages = self:getPeriodicSyncPages()
        if pages == 1 then
            return _("Every 1 page or chapter")
        end
        return string.format(_("Every %d pages or chapter"), pages)
    end
    local items = {
        {
            text = _("Browse Spine Library"),
            callback = function()
                self:showLibraryBrowser()
            end,
        },
        {
            text = getSyncActionText(),
            text_func = getSyncActionText,
            callback = function()
                self:syncShelfToDevice({ interactive = true })
            end,
        },
        {
            text = _("Sync current book now"),
            callback = function()
                self:manualSync()
            end,
        },
        {
            text = _("Sync all in-progress books now"),
            callback = function()
                self:manualSyncInProgressBooks()
            end,
        },
        {
            text = _("Upload full reading history"),
            callback = function() self:confirmBackfill("history") end,
        },
        {
            text = _("Upload saved highlights and bookmarks"),
            callback = function() self:confirmBackfill("annotations") end,
        },
        {
            text = _("Book diagnostics and retry"),
            callback = function() self:showBookDiagnostics() end,
        },
        {
            text = getChooseShelfText(),
            text_func = getChooseShelfText,
            keep_menu_open = true,
            callback = function()
                self:showChooseSyncShelfDialog()
            end,
        },
        {
            text = _("Auto-sync shelf / library when Wi-Fi is on"),
            checked_func = function()
                return self:isAutoSyncShelfEnabled()
            end,
            callback = function()
                local next_val = not self:isAutoSyncShelfEnabled()
                self.settings:saveSetting("auto_sync_shelf", next_val)
                self.settings:flush()
            end,
        },
        {
            text = _("Set download folder"),
            keep_menu_open = true,
            callback = function()
                self:showDownloadDirDialog()
            end,
        },
        {
            text = _("Auto-sync when Wi-Fi is on"),
            checked_func = function()
                return self:isAutoSyncEnabled()
            end,
            callback = function()
                self:setAutoSyncEnabled(not self:isAutoSyncEnabled())
            end,
        },
        {
            text = getPeriodicSyncMenuText(),
            text_func = getPeriodicSyncMenuText,
            sub_item_table_func = function()
                return {
                    {
                        text = _("Off"),
                        radio = true,
                        checked_func = function()
                            return self:getPeriodicSyncMode() == "off"
                        end,
                        callback = function()
                            self:setPeriodicSyncMode("off")
                        end,
                    },
                    {
                        text = getPeriodicPagesOptionText(),
                        text_func = getPeriodicPagesOptionText,
                        radio = true,
                        checked_func = function()
                            return self:getPeriodicSyncMode() == "pages"
                        end,
                        callback = function()
                            self:setPeriodicSyncMode("pages")
                        end,
                    },
                    {
                        text = _("Every chapter"),
                        radio = true,
                        checked_func = function()
                            return self:getPeriodicSyncMode() == "chapter"
                        end,
                        callback = function()
                            self:setPeriodicSyncMode("chapter")
                        end,
                    },
                    {
                        text = getPeriodicBothOptionText(),
                        text_func = getPeriodicBothOptionText,
                        radio = true,
                        separator = true,
                        checked_func = function()
                            return self:getPeriodicSyncMode() == "both"
                        end,
                        callback = function()
                            self:setPeriodicSyncMode("both")
                        end,
                    },
                    {
                        text = _("Set page interval (1-200)..."),
                        keep_menu_open = true,
                        callback = function(touchmenu_instance)
                            self:showPeriodicSyncPagesDialog(touchmenu_instance)
                        end,
                    },
                }
            end,
        },
        {
            text = _("Auto-apply remote progress"),
            checked_func = function()
                return self:isAutoApplyProgressEnabled()
            end,
            callback = function()
                local next_val = not self:isAutoApplyProgressEnabled()
                self.settings:saveSetting("auto_apply_progress", next_val)
                self.settings:flush()
            end,
        },
        {
            text = _("Configure Spine account"),
            keep_menu_open = true,
            callback = function()
                self:showConfigDialog()
            end,
        },
        {
            text = _("Add/update Spine OPDS catalog"),
            keep_menu_open = true,
            callback = function()
                self:manualRegisterOpdsCatalog()
            end,
        },
        {
            text = _("Test connection"),
            keep_menu_open = true,
            callback = function()
                self:testConnection()
            end,
        },
        {
            text = string.format(_("Check for plugin update (v%s)"), PLUGIN_VERSION),
            keep_menu_open = true,
            callback = function()
                self:checkForPluginUpdate({ interactive = true })
            end,
        },
        {
            text = _("Status & diagnostics"),
            keep_menu_open = true,
            callback = function()
                self:showDiagnostics()
            end,
        },
    }
    if canToggleWifi() then
        items[#items+1] = {
            text = _("Enable Wi-Fi to sync before sleep"),
            checked_func = function() return self:isEnableWifiOnSleepEnabled() end,
            callback = function()
                self.settings:saveSetting("enable_wifi_on_sleep", not self:isEnableWifiOnSleepEnabled())
                self.settings:flush()
            end,
        }
    end
    return items
end

function SpineSync:showConfigDialog()
    local has_key = self:getAuthKey() ~= ""
    local dialog
    dialog = MultiInputDialog:new{
        title = _("Spine Account Settings"),
        fields = {
            {
                text = self:getServerURL(),
                hint = _("Server URL (e.g. https://spine.example.com)"),
            },
            {
                text = self:getUsername(),
                hint = _("Username"),
            },
            {
                text = "",
                text_type = "password",
                hint = has_key and _("Sync password (leave blank to keep current)") or _("Sync password"),
            },
            {
                text = self:getOpdsURL(),
                hint = _("OPDS catalog URL (optional)"),
            },
        },
        buttons = {
            {
                {
                    text = _("Cancel"),
                    id = "close",
                    callback = function()
                        UIManager:close(dialog)
                    end,
                },
                {
                    text = _("Save"),
                    is_enter_default = true,
                    callback = function()
                        local fields = dialog:getFields()
                        local new_url = normalizeServerURL(fields[1] or "")
                        local new_user = trim(fields[2] or "")
                        local new_pass = fields[3] or ""
                        local new_opds = trim(fields[4] or "")

                        if new_url ~= "" and not isValidHTTPURL(new_url) then
                            UIManager:show(InfoMessage:new{
                                text = _("Server URL must start with http:// or https://"),
                                timeout = 4,
                            })
                            return
                        end
                        if new_opds ~= "" and not isValidHTTPURL(new_opds) then
                            UIManager:show(InfoMessage:new{
                                text = _("OPDS URL must start with http:// or https://"),
                                timeout = 4,
                            })
                            return
                        end

                        local switched = new_url ~= self:getServerURL() or new_user ~= self:getUsername()
                        if new_pass ~= "" then
                            local ok_hash, hashed = pcall(md5Hex, new_pass)
                            if not ok_hash or not hashed then
                                UIManager:show(InfoMessage:new{
                                    text = _("Could not hash sync password (MD5 unavailable)."),
                                    timeout = 4,
                                })
                                return
                            end
                            self.settings:saveSetting("auth_key", hashed)
                        elseif switched then
                            self.settings:saveSetting("auth_key", "")
                        end
                        self.settings:saveSetting("server_url", new_url)
                        self.settings:saveSetting("username", new_user)
                        self.settings:saveSetting("opds_url", new_opds)
                        self.settings:flush()
                        self:activateAccount()
                        if new_opds ~= "" then
                            self:registerOpdsCatalog(false)
                        end
                        UIManager:close(dialog)
                        UIManager:show(InfoMessage:new{
                            text = _("Spine Sync settings saved."),
                            timeout = 2,
                        })
                    end,
                },
            },
        },
    }
    UIManager:show(dialog)
    dialog:onShowKeyboard()
end

function SpineSync:showPeriodicSyncPagesDialog(touchmenu_instance)
    if not SpinWidget then
        UIManager:show(InfoMessage:new{
            text = _("Page interval picker is unavailable."),
            timeout = 3,
        })
        return
    end
    local spin = SpinWidget:new{
        title_text = _("Periodic sync page interval"),
        info_text = _("Sync reading progress silently after this many page turns when Wi-Fi is already on."),
        value = self:getPeriodicSyncPages(),
        value_min = PERIODIC_SYNC_MIN_PAGES,
        value_max = PERIODIC_SYNC_MAX_PAGES,
        value_step = 1,
        value_hold_step = 5,
        ok_text = _("Save"),
        callback = function(spin_widget)
            local val = spin_widget and spin_widget.value or self:getPeriodicSyncPages()
            self:setPeriodicSyncPages(val)
            if self:getPeriodicSyncMode() == "off" then
                self:setPeriodicSyncMode("pages")
            end
            if touchmenu_instance and type(touchmenu_instance.updateItems) == "function" then
                pcall(touchmenu_instance.updateItems, touchmenu_instance)
            end
        end,
    }
    UIManager:show(spin)
end

function SpineSync:runWithNetwork(action)
    if self:isOnline() then
        action()
        return
    end
    local run = NetworkMgr and NetworkMgr.runWhenConnected
    if type(run) ~= "function" and NetworkMgr then run = NetworkMgr.runWhenOnline end
    if type(run) == "function" then
        local token = self._account_token
        run(NetworkMgr, function()
            if token ~= self._account_token then return end
            token = nil -- one-shot, even if the manager calls back twice
            if self:isConfigured() and not self._sync_in_progress then action() end
        end)
        return
    end
    UIManager:show(InfoMessage:new{
        text = _("Network is offline. Connect to Wi-Fi and try again."),
        timeout = 3,
    })
end

function SpineSync:testConnection()
    if not self:isConfigured() then
        UIManager:show(InfoMessage:new{
            text = _("Please configure Server URL, Username, and Sync Password first."),
            timeout = 4,
        })
        return
    end

    self:runWithNetwork(function()
        local base_url = self:getServerURL()
        local status, body, err = self:httpRequest("GET", base_url .. "/users/auth", nil, 10)
        if status == 404 and not base_url:match("/kosync$") then
            local fallback_status, fallback_body, fallback_err =
                self:httpRequest("GET", base_url .. "/kosync/users/auth", nil, 10)
            if fallback_status and fallback_status ~= 404 then
                status, body, err = fallback_status, fallback_body, fallback_err
            end
        end

        if err then
            UIManager:show(InfoMessage:new{
                text = _("Connection failed: ") .. tostring(err),
                timeout = 4,
            })
            return
        end

        if status == 200 and type(body) == "table" and body.authorized == "OK" then
            UIManager:show(InfoMessage:new{
                text = _("Connected to Spine server successfully."),
                timeout = 3,
            })
        elseif status == 401 or status == 403 then
            UIManager:show(InfoMessage:new{
                text = _("Authentication failed. Check your username and sync password."),
                timeout = 4,
            })
        else
            UIManager:show(InfoMessage:new{
                text = string.format(_("Unexpected server response (HTTP %s)."), tostring(status)),
                timeout = 4,
            })
        end
    end)
end

-- Explicit marks block position sync even when the date cannot be uploaded.
local summaryKeys = { complete = "finished", abandoned = "on_hold" }
local summaryLabels = { finished = "Finished", on_hold = "On hold" }
local function summaryKey(ds)
    local summary = ds and ds:readSetting("summary")
    if type(summary) == "table" then return summaryKeys[summary.status], summary end
end

-- Keep account and document ownership with the data, not the filename.
function SpineSync:ownsSidecar(ds, hash)
    if not ds then return false end
    local marker = ds:readSetting("spine_sync")
    if marker ~= nil then
        return type(marker) == "table" and marker.scope == self.scope and marker.document == hash
    end
    if self.state:readSetting("session_start") then
        -- After switching accounts do not adopt unmarked reading history.
        local items = ds:readSetting("annotations")
        if self.ui and ds == self.ui.doc_settings and next(self:getLocalAnnotationsList()) then return false end
        if summaryKey(ds) or (type(items) == "table" and next(items)) or ds:readSetting("last_xpointer")
            or ds:readSetting("last_page") or (tonumber(ds:readSetting("percent_finished")) or 0) > 0
        then return false end
    end
    return true
end

function SpineSync:getProgressTimestamp(doc_hash)
    local saved = self:getProgressState(doc_hash)
    return math.max(saved.timestamp, saved.dirty and saved.last_page_turn_ts or 0,
        self._dirty_progress_by_doc[doc_hash] and self._last_page_turn_by_doc[doc_hash] or 0)
end

function SpineSync:getProgressState(doc_hash)
    if type(doc_hash) ~= "string" or doc_hash == "" or not self.state then
        return {
            progress = nil,
            percentage = nil,
            timestamp = 0,
            last_page_turn_ts = 0,
        }
    end
    local legacy_ts = 0
    local ts_map = self.state:readSetting(self.state_prefix .. "progress_ts")
    if type(ts_map) == "table" then
        legacy_ts = tonumber(ts_map[doc_hash]) or 0
    end

    local state_map = self.state:readSetting(self.state_prefix .. "progress_state")
    local entry = type(state_map) == "table" and state_map[doc_hash] or nil
    if type(entry) == "table" then
        local entry_ts = tonumber(entry.timestamp) or 0
        if legacy_ts > entry_ts then
            entry_ts = legacy_ts
        end
        local pct = tonumber(entry.percentage)
        return {
            progress = (type(entry.progress) == "string" and entry.progress ~= "") and entry.progress or nil,
            percentage = pct ~= nil and clampPercentage(pct) or nil,
            timestamp = entry_ts,
            last_page_turn_ts = tonumber(entry.last_page_turn_ts) or 0,
            dirty = entry.dirty == true or (entry.dirty == nil and (tonumber(entry.last_page_turn_ts) or 0) > entry_ts),
            pending = entry.pending,
        }
    end

    return {
        progress = nil,
        percentage = nil,
        timestamp = legacy_ts,
        last_page_turn_ts = 0,
    }
end

function SpineSync:saveProgressState(doc_hash, ts, progress, percentage, opts)
    if type(doc_hash) ~= "string" or doc_hash == "" or not self.state then
        return
    end
    opts = opts or {}
    local ts_num = tonumber(ts)
    if ts_num == nil then
        ts_num = os.time()
    end

    local state_map = self.state:readSetting(self.state_prefix .. "progress_state")
    if type(state_map) ~= "table" then
        state_map = {}
    end
    local prev = type(state_map[doc_hash]) == "table" and state_map[doc_hash] or {}
    local next_progress = (type(progress) == "string" and progress ~= "") and progress or prev.progress
    local pct_num = tonumber(percentage)
    local next_pct = pct_num ~= nil and clampPercentage(pct_num) or prev.percentage
    local next_turn_ts = tonumber(opts.last_page_turn_ts)
    if next_turn_ts == nil then
        next_turn_ts = tonumber(self._last_page_turn_by_doc and self._last_page_turn_by_doc[doc_hash])
            or tonumber(prev.last_page_turn_ts)
            or 0
    end

    state_map[doc_hash] = {
        progress = next_progress,
        percentage = next_pct,
        timestamp = ts_num,
        last_page_turn_ts = next_turn_ts,
        dirty = false,
    }
    self._dirty_progress_by_doc[doc_hash] = false
    self.state:saveSetting(self.state_prefix .. "progress_state", state_map)
    self.state:flush()
end

function SpineSync:persistPendingPageTurn(doc_hash, changed)
    if not doc_hash and self:hasActiveDocument() then
        doc_hash = self:getDocumentHash()
    end
    if type(doc_hash) ~= "string" or doc_hash == "" or not self.state then
        return
    end
    local turn_ts = tonumber(self._last_page_turn_by_doc and self._last_page_turn_by_doc[doc_hash])
    if not turn_ts or turn_ts <= 0 or not self._dirty_progress_by_doc[doc_hash] then
        return
    end
    local state_map = self.state:readSetting(self.state_prefix .. "progress_state")
    if type(state_map) ~= "table" then
        state_map = {}
    end
    local pending = self._dirty_progress_by_doc[doc_hash]
    local entry = state_map[doc_hash] or { timestamp = self:getProgressState(doc_hash).timestamp }
    local path = self:hasActiveDocument() and self.ui.document.file or nil
    if not changed and entry.dirty and entry.last_page_turn_ts == turn_ts and entry.pending == pending and entry.path == path then return end
    entry.path = path
    -- Keep the pending position separate from the last acknowledged position.
    -- A replacement sidecar must not inherit this turn's timestamp for page 1.
    entry.pending = pending
    entry.last_page_turn_ts = turn_ts
    entry.dirty = true
    state_map[doc_hash] = entry
    self.state:saveSetting(self.state_prefix .. "progress_state", state_map)
    self.state:flush()
end

function SpineSync:getHashCache()
    local cache = self.state:readSetting("hash_cache")
    if type(cache) ~= "table" then
        return {}
    end
    return cache
end

function SpineSync:saveHashCache(cache)
    local count = 0
    for _ in pairs(cache) do
        count = count + 1
    end
    if count > MAX_HASH_CACHE_ENTRIES then
        local entries = {}
        for k, v in pairs(cache) do
            table.insert(entries, {
                key = k,
                val = v,
                mtime = (type(v) == "table" and tonumber(v.mtime)) or 0,
            })
        end
        table.sort(entries, function(a, b)
            return a.mtime > b.mtime
        end)
        local pruned = {}
        for i = 1, math.min(#entries, MAX_HASH_CACHE_ENTRIES) do
            pruned[entries[i].key] = entries[i].val
        end
        cache = pruned
    end
    self.state:saveSetting("hash_cache", cache)
    self.state:flush()
end

-- Built-in Reading Progress Sync

local function progressRequest(self, hash, payload, timeout)
    local url = self:getServerURL() .. "/syncs/progress"
    if not payload then url = url .. "/" .. hash end
    local status, resp, err = self:httpRequest(payload and "PUT" or "GET", url, payload, timeout or 15)
    if err then return nil, err end
    if status == 401 or status == 403 then
        return nil, "Authentication failed (HTTP " .. tostring(status) .. ")"
    end
    if status ~= 200 or type(resp) ~= "table" or (resp.document and resp.document ~= hash) then
        return nil, "Progress " .. (payload and "push" or "pull") .. " failed (HTTP " .. tostring(status) .. ")"
    end
    return resp
end

local function putProgress(self, hash, position, ts, timeout, retry, metadata)
    local receipt, err = progressRequest(self, hash, {
        document = hash,
        progress = position.progress,
        percentage = position.percentage,
        timestamp = ts > 0 and ts or nil,
        device = self:getDeviceModel(),
        device_id = self:getDeviceID(),
        metadata = metadata,
    }, timeout)
    if not receipt then return nil, err end
    local receipt_ts = tonumber(receipt.timestamp)
    if receipt.accepted == true or (receipt.accepted == nil and not retry) then
        return { timestamp = receipt_ts or (ts > 0 and ts or os.time()),
            progress = position.progress, percentage = position.percentage }
    end

    -- A rejection dates the winner, not our turn. A legacy retry receipt
    -- is ambiguous even if both turns happened within the same second.
    local winner, get_err = progressRequest(self, hash, nil, timeout)
    if not winner then return nil, get_err end
    local winner_ts = tonumber(winner.timestamp) or 0
    if winner_ts <= 0 or winner_ts < (receipt_ts or 0) or winner_ts < self:getProgressState(hash).timestamp
        or ((receipt_ts or 0) <= 0 and winner_ts <= self:getProgressTimestamp(hash))
        or ((type(winner.progress) ~= "string" or winner.progress == "") and not tonumber(winner.percentage)) then
        return nil, "Missing or stale progress winner"
    end
    return { timestamp = winner_ts, progress = winner.progress, percentage = winner.percentage, device = winner.device }, nil, true
end

function SpineSync:pushCurrentProgress(opts)
    opts = opts or {}
    local doc_hash = self:getDocumentHash()
    if not doc_hash then
        return false, "no_document"
    end

    if not self:ownsSidecar(self.ui.doc_settings, doc_hash) then return false, "foreign_sidecar" end
    local mark = summaryKey(self.ui.doc_settings)
    if mark then return true, { skipped = true, reason = mark } end
    local saved = self:getProgressState(doc_hash)
    local turn = self._dirty_progress_by_doc[doc_hash]
    local dirty = turn or (saved.dirty and saved.pending)
    if dirty and dirty.winner then
        -- Waiting for the reader to apply or confirm, not another upload.
        return true, { skipped = true, reason = "awaiting_apply", percentage = dirty.percentage }
    end
    local local_progress, local_pct = self:getCurrentProgress()
    local progress, percentage = local_progress, local_pct
    if type(dirty) == "table" then
        progress, percentage = dirty.progress, dirty.percentage
    end
    if type(progress) ~= "string" or progress == "" then
        return false, "no_progress"
    end

    if not opts.force then
        if not dirty
            and type(saved.progress) == "string"
            and saved.progress ~= ""
            and type(saved.percentage) == "number"
            and progress == saved.progress
            and math.abs(percentage - saved.percentage) < PROGRESS_DIFF_THRESHOLD
        then
            logger.dbg("SpineSync: skipping progress push (unchanged):", doc_hash)
            self._periodic_pages_since_sync[doc_hash] = 0
            local cur_pageno = self:getCurrentPageNumber(progress)
            local cur_chapter = self:getCurrentChapterKey(cur_pageno, progress)
            if cur_chapter ~= nil then
                self._last_chapter_by_doc[doc_hash] = cur_chapter
            end
            return true, {
                skipped = true,
                reason = "unchanged",
                percentage = percentage,
                progress = progress,
                timestamp = saved.timestamp or 0,
            }
        end

        if opts.auto and not dirty then
            logger.dbg("SpineSync: skipping auto progress push (not dirty):", doc_hash)
            return true, {
                skipped = true,
                reason = "not_dirty",
                percentage = percentage,
                progress = progress,
                timestamp = (type(saved) == "table" and saved.timestamp) or 0,
            }
        end
    end

    local push_ts = tonumber(self._last_page_turn_by_doc[doc_hash]) or 0
    if push_ts <= 0 and type(saved) == "table" then
        push_ts = tonumber(saved.last_page_turn_ts) or 0
    end

    -- A failed turn can next be sent by suspend, close or an idle task.
    -- A fresh page update replaces the table, even within the same second.
    local position = dirty or { progress = progress, percentage = percentage }
    local winner, err, fetched = putProgress(self, doc_hash, position, push_ts, opts.timeout,
        opts.retry or position.failed, self:getDocumentMetadata())
    if self._dirty_progress_by_doc[doc_hash] ~= turn then return false, "Page turn changed" end
    if not winner then
        if turn then
            turn.failed = true
            self:persistPendingPageTurn(doc_hash, true)
        end
        return false, err
    end

    local ts = winner.timestamp
    if fetched or (turn and positionsDiffer(progress, percentage, local_progress, local_pct)) then
        -- An accepted turn can be ahead of the opening position. Reuse the
        -- normal jump/confirmation path, without a second GET on rejection.
        local ok, result = self:pullCurrentProgress({ winner = winner, quiet = true,
            offline = fetched or not opts.retry, timeout = opts.timeout })
        if not ok then return false, result end
        if not result.updated and not result.prompted and result.reason ~= "same_position" then
            return false, "Progress rejected; remote position not applied"
        end
        return true, { skipped = true, reason = "reconciled", percentage = result.percentage or percentage }
    end
    self:saveProgressState(doc_hash, ts, progress, percentage, {
        last_page_turn_ts = push_ts,
    })
    self._periodic_pages_since_sync[doc_hash] = 0
    local cur_pageno = self:getCurrentPageNumber(progress)
    local cur_chapter = self:getCurrentChapterKey(cur_pageno, progress)
    if cur_chapter ~= nil then
        self._last_chapter_by_doc[doc_hash] = cur_chapter
    end
    return true, {
        timestamp = ts,
        percentage = percentage,
        progress = progress,
    }
end

function SpineSync:jumpToRemoteProgress(progress, percentage)
    if not self.ui or type(self.ui.handleEvent) ~= "function" or not Event then
        return false
    end

    local prev_flag = self._applying_remote_jump
    self._applying_remote_jump = true
    local ok_call, jumped = pcall(function()
        if type(progress) == "string" and progress:match("^/body/") then
            local ok = pcall(self.ui.handleEvent, self.ui, Event:new("GotoXPointer", progress))
            if ok then
                return true
            end
        end

        if self.ui.document and type(self.ui.document.info) == "table" and self.ui.document.info.has_pages then
            local page_num = tonumber(progress)
            if page_num and page_num >= 1 then
                local ok = pcall(self.ui.handleEvent, self.ui, Event:new("GotoPage", math.floor(page_num)))
                if ok then
                    return true
                end
            end
        end

        if type(percentage) == "number" then
            local ok = pcall(self.ui.handleEvent, self.ui, Event:new("GotoPercent", clampPercentage(percentage) * 100))
            return ok
        end

        return false
    end)
    self._applying_remote_jump = prev_flag

    if not ok_call then
        logger.warn("SpineSync: error during jumpToRemoteProgress:", jumped)
        return false
    end
    return jumped == true
end

local function percentageSeed(ds)
    local seed = ds:readSetting("spine_progress_seed")
    if type(seed) == "table" and type(seed.timestamp) == "number" and type(seed.percentage) == "number" then
        return seed
    end
end

function SpineSync:pullCurrentProgress(opts)
    opts = opts or {}
    local doc_hash = self:getDocumentHash()
    if not doc_hash then
        return false, "no_document"
    end

    local scope, ds = self.scope, self.ui.doc_settings
    if not self:ownsSidecar(ds, doc_hash) then return false, "foreign_sidecar" end
    local mark = summaryKey(ds)
    if mark then return true, { updated = false, reason = mark } end
    local dirty = self._dirty_progress_by_doc[doc_hash]
    local winner = opts.winner or (dirty and dirty.winner)
    local resp, err
    if not opts.offline then resp, err = progressRequest(self, doc_hash, nil, opts.timeout) end
    if self._dirty_progress_by_doc[doc_hash] ~= dirty then return false, "Page turn changed" end
    local last_ts = self:getProgressTimestamp(doc_hash)
    local seed = percentageSeed(ds)
    -- Prefer a newer live position, but a missing/older GET (or no network)
    -- must not strand a newly downloaded book on its first page.
    local live_ts = resp and tonumber(resp.timestamp) or 0
    if winner and live_ts <= winner.timestamp then resp = winner end
    local use_seed = not winner and seed and seed.timestamp >= last_ts and not dirty and not self:getProgressState(doc_hash).dirty
        and live_ts <= seed.timestamp
    if use_seed and (live_ts < seed.timestamp or not resp or not resp.progress or resp.progress == "") then
        resp = seed
    end
    if not resp then return false, err end

    local remote_progress = type(resp.progress) == "string" and resp.progress or ""
    local remote_ts = tonumber(resp.timestamp) or 0
    if remote_progress == "" and resp.percentage == nil then
        return true, { updated = false, reason = "empty" }
    end

    if remote_ts <= last_ts and not use_seed and not winner then
        return true, { updated = false, reason = "not_newer" }
    end

    local remote_pct = clampPercentage(resp.percentage or 0)
    local local_progress, local_pct = self:getCurrentProgress()

    if isRegressionGuardTriggered(local_pct, remote_pct)
        or (dirty and isRegressionGuardTriggered(dirty.percentage, remote_pct)) then
        logger.dbg("SpineSync: ignoring remote progress regression to <1% while local >5%")
        return true, { updated = false, reason = "regression_guard" }
    end

    -- A confirmed winner needs application, not another PUT. Keep it with
    -- this turn if the reader closes before confirmation or a flush fails.
    if winner and dirty and resp ~= dirty.winner then
        dirty.winner = { timestamp = remote_ts, progress = remote_progress, percentage = remote_pct, device = resp.device }
        self:persistPendingPageTurn(doc_hash, true)
    end
    local differs = (remote_progress ~= "" and remote_progress ~= (local_progress or ""))
        or (math.abs(remote_pct - local_pct) >= PROGRESS_DIFF_THRESHOLD)

    local function commitPosition(synced_prog, synced_pct)
        local changes = {
            percent_finished = synced_pct,
            spine_sync = ds:readSetting("spine_sync") or { scope = scope, document = doc_hash },
        }
        if self.ui.document.info and self.ui.document.info.has_pages then
            changes.last_page = tonumber(synced_prog)
        elseif synced_prog:match("^[/#]") then
            changes.last_xpointer = synced_prog
        end
        if seed then
            if not changes.last_page and not changes.last_xpointer then return false end
            changes.spine_progress_seed = false
        end
        -- A remote jump is not a page turn, even if the sidecar write fails.
        self._last_observed_by_doc[doc_hash] = {
            progress = synced_prog,
            percentage = synced_pct,
        }
        if not persistSettings(ds, changes) then return false end
        self:saveProgressState(doc_hash, remote_ts, synced_prog, synced_pct)
        self._periodic_pages_since_sync[doc_hash] = 0
        local cur_pageno = self:getCurrentPageNumber(synced_prog)
        self._last_chapter_by_doc[doc_hash] = self:getCurrentChapterKey(cur_pageno, synced_prog)
        return true
    end

    if not differs then
        if not commitPosition(local_progress or remote_progress, local_pct) then
            return false, "Could not save reading progress"
        end
        return true, { updated = false, reason = "same_position" }
    end

    local remote_device = (type(resp.device) == "string" and resp.device ~= "")
        and resp.device or _("another device")
    local pct_display = math.floor(remote_pct * 100 + 0.5)

    local function stillCurrent()
        return self.scope == scope and self:getDocumentHash() == doc_hash and self.ui.doc_settings == ds
            and not summaryKey(ds) and self:ownsSidecar(ds, doc_hash)
            and self._dirty_progress_by_doc[doc_hash] == dirty and percentageSeed(ds) == seed
            and self:getProgressTimestamp(doc_hash) == last_ts
    end
    local function applyJump()
        if not stillCurrent() then return false end
        local jumped = self:jumpToRemoteProgress(remote_progress, remote_pct)
        if not jumped then return false end
        local cur_prog, cur_pct = self:getCurrentProgress()
        if type(cur_prog) == "string" and cur_prog ~= ""
            and positionsDiffer(cur_prog, cur_pct, local_progress, local_pct) then
            return commitPosition(cur_prog, cur_pct)
        end
        -- Dispatch alone is not proof of movement. A percentage has no
        -- locator we can safely save if the reader ignored GotoPercent.
        if remote_progress == "" or seed then return false end
        return commitPosition(remote_progress, remote_pct)
    end

    if self:isAutoApplyProgressEnabled() then
        if not applyJump() then return false, "Could not apply remote progress" end
        if not opts.quiet then
            UIManager:show(InfoMessage:new{
                text = string.format(_("Synced to %d%% from %s"), pct_display, remote_device),
                timeout = 2,
            })
        end
        return true, {
            updated = true,
            percentage = remote_pct,
            device = remote_device,
            timestamp = remote_ts,
        }
    end

    if ConfirmBox then
        -- Reconnect may supply a newer position while the offline seed's
        -- confirmation is still visible. Only the latest offer can commit.
        local previous = self._progress_prompt
        if previous and previous.ds == ds and previous.timestamp >= remote_ts and previous.dirty == dirty then
            return true, { updated = false, prompted = true }
        end
        local prompt = { ds = ds, timestamp = remote_ts, dirty = dirty }
        self._progress_prompt = prompt
        UIManager:show(ConfirmBox:new{
            text = string.format(
                _("Sync reading progress to %d%% from %s?"),
                pct_display,
                remote_device
            ),
            ok_text = _("Sync"),
            cancel_text = _("Keep current"),
            ok_callback = function()
                if self._progress_prompt ~= prompt then return end
                self._progress_prompt = nil
                applyJump()
            end,
            cancel_callback = function()
                if self._progress_prompt ~= prompt then return end
                self._progress_prompt = nil
                if stillCurrent() then commitPosition(local_progress or "", local_pct) end
            end,
        })
    end

    return true, {
        updated = false,
        prompted = true,
        percentage = remote_pct,
        device = remote_device,
        timestamp = remote_ts,
    }
end

-- Highlights & Bookmarks Sync

function SpineSync:getLocalAnnotationsList()
    if self.ui and self.ui.annotation and type(self.ui.annotation.annotations) == "table" then
        return self.ui.annotation.annotations
    end
    if self.ui and self.ui.doc_settings and type(self.ui.doc_settings.readSetting) == "function" then
        local saved = self.ui.doc_settings:readSetting("annotations")
        if type(saved) == "table" then
            return saved
        end
    end
    return {}
end

function SpineSync:refreshLocalAnnotations(annotations, refresh_ui)
    if self.ui and self.ui.annotation then
        self.ui.annotation.annotations = annotations
    end
    if refresh_ui and self.ui then
        pcall(function()
            if self.ui.bookmark and type(self.ui.bookmark.setDogearVisibility) == "function" then
                self.ui.bookmark:setDogearVisibility()
            end
        end)
        if self.ui.view then
            pcall(UIManager.setDirty, UIManager, self.ui.view, "ui")
        end
    end
end

-- Statistics is optional. Use the reader's live list for an open book and
-- BookmarkBrowser's explicit-list API for a closed one. Never emit an edit event.
local function refreshAnnotationCounts(ui, ds, hash, annotations, filepath)
    local stats = ui and ui.statistics
    if not stats or (stats.settings and stats.settings.is_enabled == false)
        or (type(stats.isEnabled) == "function" and not stats:isEnabled()) then return end
    if not filepath then
        if type(stats.data) ~= "table" or not ui.annotation
            or type(ui.annotation.getNumberOfHighlightsAndNotes) ~= "function" then return end
        local highlights, notes = ui.annotation:getNumberOfHighlightsAndNotes()
        if type(highlights) == "number" and type(notes) == "number" then
            stats.data.highlights, stats.data.notes = highlights, notes
        end
        return
    end

    if type(stats.updateBookAnnotationsNumber) ~= "function" then return end
    local saved = ds:readSetting("doc_props")
    if type(saved) ~= "table" then return end
    local props = {}
    for k, v in pairs(saved) do props[k] = v end
    if ui.bookinfo and type(ui.bookinfo.extendProps) == "function" then
        ui.bookinfo.extendProps(props, filepath)
    end
    local counter = require("apps/reader/modules/readerannotation")
    local highlights, notes = counter:getNumberOfHighlightsAndNotes(annotations)
    if type(highlights) == "number" and type(notes) == "number" then
        stats:updateBookAnnotationsNumber(props, hash, highlights, notes)
    end
end

function SpineSync:extractLocalPayload(annotations)
    local out_annotations = {}
    local out_bookmarks = {}

    for _, item in ipairs(annotations) do
        if isHighlightItem(item) then
            local key = annotationKeyForItem(item)
            local entry = {
                key = key,
                datetime = type(item.datetime) == "string" and item.datetime or "",
                pos0 = item.pos0,
                pos1 = item.pos1,
                text = type(item.text) == "string" and item.text or "",
                note = type(item.note) == "string" and item.note or "",
                color = type(item.color) == "string" and item.color or "",
                drawer = item.drawer,
                chapter = type(item.chapter) == "string" and item.chapter or "",
                pageno = math.floor(tonumber(item.pageno) or 0),
            }
            if type(item.datetime_updated) == "string" and item.datetime_updated ~= "" then
                entry.datetime_updated = item.datetime_updated
            end
            table.insert(out_annotations, entry)
        else
            local pos = getBookmarkPos(item)
            if pos then
                local key = bookmarkKeyForItem(item, pos)
                local note = ""
                if type(item.note) == "string" and item.note ~= "" then
                    note = item.note
                elseif type(item.text) == "string" then
                    note = item.text
                end
                table.insert(out_bookmarks, {
                    key = key,
                    datetime = type(item.datetime) == "string" and item.datetime or "",
                    datetime_updated = type(item.datetime_updated) == "string" and item.datetime_updated ~= ""
                        and item.datetime_updated or nil,
                    pos = pos,
                    note = note,
                    chapter = type(item.chapter) == "string" and item.chapter or "",
                    pageno = math.floor(tonumber(item.pageno) or 0),
                })
            end
        end
    end

    return out_annotations, out_bookmarks
end

-- Older servers echo TruncateUTF8(input, limit). Preserve the local suffix
-- only for that exact byte prefix, not for unrelated edits or note clears.
local function mergeText(original, remote, limit, bookmark)
    if type(original) == "string" and #original > limit then
        local value = bookmark and trim(original) or original
        local n = limit
        while n > 0 and (value:byte(n + 1) or 0) >= 128 and value:byte(n + 1) < 192 do
            n = n - 1
        end
        local prefix = value:sub(1, n)
        if remote == (bookmark and trim(prefix) or prefix) then return original end
    end
    return type(remote) == "string" and remote ~= "" and remote or nil
end

function SpineSync:applyRemoteChanges(annotations, resp)
    local changed = false
    local stats = {
        annotations_upserted = 0,
        annotations_deleted = 0,
        bookmarks_upserted = 0,
        bookmarks_deleted = 0,
    }

    local remote_ann = type(resp.annotations) == "table" and resp.annotations or {}
    local remote_bm = type(resp.bookmarks) == "table" and resp.bookmarks or {}

    -- Apply deletions first (iterate backwards when removing).
    local ann_delete_set = {}
    if type(remote_ann.delete) == "table" then
        for _, k in ipairs(remote_ann.delete) do
            if type(k) == "string" and k ~= "" then
                ann_delete_set[k] = true
            end
        end
    end
    local bm_delete_set = {}
    if type(remote_bm.delete) == "table" then
        for _, k in ipairs(remote_bm.delete) do
            if type(k) == "string" and k ~= "" then
                bm_delete_set[k] = true
            end
        end
    end

    for i = #annotations, 1, -1 do
        local item = annotations[i]
        if isHighlightItem(item) then
            local key = annotationKeyForItem(item)
            if ann_delete_set[key] then
                table.remove(annotations, i)
                changed = true
                stats.annotations_deleted = stats.annotations_deleted + 1
            end
        else
            local pos = getBookmarkPos(item)
            if pos then
                local key = bookmarkKeyForItem(item, pos)
                if bm_delete_set[key] then
                    table.remove(annotations, i)
                    changed = true
                    stats.bookmarks_deleted = stats.bookmarks_deleted + 1
                end
            end
        end
    end

    -- Build lookup indices for remaining local items.
    local local_ann_by_key = {}
    local local_bm_by_key, local_bm_by_pos = {}, {}
    for _, item in ipairs(annotations) do
        if isHighlightItem(item) then
            local k = annotationKeyForItem(item)
            local_ann_by_key[k] = item
            local dt = type(item.datetime) == "string" and item.datetime or ""
            local fallback_k = md5Hex(dt .. "|" .. item.pos0)
            if not local_ann_by_key[fallback_k] then
                local_ann_by_key[fallback_k] = item
            end
        else
            local pos = getBookmarkPos(item)
            if pos then
                local k = bookmarkKeyForItem(item, pos)
                local_bm_by_key[k] = item
                local_bm_by_pos[pos] = item
                local dt = type(item.datetime) == "string" and item.datetime or ""
                local fallback_k = md5Hex(dt .. "|" .. pos)
                if not local_bm_by_key[fallback_k] then
                    local_bm_by_key[fallback_k] = item
                end
            end
        end
    end

    -- Apply annotation upserts.
    if type(remote_ann.upsert) == "table" then
        for _, remote in ipairs(remote_ann.upsert) do
            if type(remote) == "table"
                and type(remote.pos0) == "string" and remote.pos0 ~= ""
                and type(remote.pos1) == "string" and remote.pos1 ~= ""
            then
                local dt = type(remote.datetime) == "string" and remote.datetime ~= ""
                    and remote.datetime or os.date("%Y-%m-%d %H:%M:%S")
                local rkey = (type(remote.key) == "string" and remote.key ~= "")
                    and remote.key or md5Hex(dt .. "|" .. remote.pos0)
                local existing = local_ann_by_key[rkey]
                    or local_ann_by_key[md5Hex(dt .. "|" .. remote.pos0)]
                local entry = existing or {}

                entry._spine_key = rkey
                entry.datetime = dt
                if type(remote.datetime_updated) == "string" and remote.datetime_updated ~= "" then
                    entry.datetime_updated = remote.datetime_updated
                end
                entry.pos0 = remote.pos0
                entry.pos1 = remote.pos1
                entry.page = remote.pos0
                entry.text = mergeText(entry.text, remote.text, 4096) or ""
                entry.note = mergeText(entry.note, remote.note, 5000)
                entry.color = (type(remote.color) == "string" and remote.color ~= "")
                    and remote.color or (entry.color or "yellow")
                entry.drawer = (type(remote.drawer) == "string" and remote.drawer ~= "")
                    and remote.drawer or (entry.drawer or "lighten")
                if type(remote.chapter) == "string" and remote.chapter ~= "" then
                    entry.chapter = remote.chapter
                end
                local pageno = tonumber(remote.pageno)
                if pageno and pageno > 0 then
                    entry.pageno = math.floor(pageno)
                end

                if not existing then
                    table.insert(annotations, entry)
                    local_ann_by_key[rkey] = entry
                end
                changed = true
                stats.annotations_upserted = stats.annotations_upserted + 1
            end
        end
    end

    -- Apply bookmark upserts.
    if type(remote_bm.upsert) == "table" then
        for _, remote in ipairs(remote_bm.upsert) do
            if type(remote) == "table" and type(remote.pos) == "string" and remote.pos ~= "" then
                -- The server also matches by position when another device
                -- created the same bookmark with a different key.
                local prior = local_bm_by_key[remote.key] or local_bm_by_pos[remote.pos]
                local dt = type(remote.datetime) == "string" and remote.datetime ~= ""
                    and remote.datetime or (prior and prior.datetime) or os.date("%Y-%m-%d %H:%M:%S")
                local rkey = (type(remote.key) == "string" and remote.key ~= "")
                    and remote.key or md5Hex(dt .. "|" .. remote.pos)
                local existing = local_bm_by_key[rkey]
                    or local_bm_by_key[md5Hex(dt .. "|" .. remote.pos)] or prior
                local entry = existing or {}

                entry._spine_key = rkey
                entry.datetime = dt
                -- The server returns the winner, including on ties. A legacy
                -- echo without an edit time must not erase the local one.
                if type(remote.datetime_updated) == "string" and remote.datetime_updated ~= "" then
                    entry.datetime_updated = remote.datetime_updated
                end
                entry.pos0 = remote.pos
                entry.page = remote.pos
                entry.drawer = nil
                -- A previous note mirrored into text must not become the
                -- fallback upload after the winning note has been cleared.
                if entry.text == entry.note then entry.text = nil end
                if type(remote.note) == "string" and remote.note ~= "" then
                    entry.note = mergeText(entry.note or entry.text, remote.note, 500, true)
                    if type(entry.text) ~= "string" or entry.text == "" then
                        entry.text = remote.note
                    end
                else
                    entry.note = nil
                    if type(entry.text) ~= "string" then
                        entry.text = (type(remote.chapter) == "string" and remote.chapter) or ""
                    end
                end
                if type(remote.chapter) == "string" and remote.chapter ~= "" then
                    entry.chapter = remote.chapter
                end
                local pageno = tonumber(remote.pageno)
                if pageno and pageno > 0 then
                    entry.pageno = math.floor(pageno)
                end

                if not existing then
                    table.insert(annotations, entry)
                    local_bm_by_key[rkey] = entry
                end
                changed = true
                stats.bookmarks_upserted = stats.bookmarks_upserted + 1
            end
        end
    end

    return changed, stats
end

-- Fingerprint only wire values. Length framing keeps arbitrary note text
-- unambiguous; sorting makes ReaderAnnotation's page ordering irrelevant.
local fingerprintFields = { "key", "datetime", "datetime_updated", "pos", "pos0", "pos1",
    "text", "note", "color", "drawer", "chapter", "pageno" }
local function annotationSnapshot(highlights, bookmarks)
    local rows = {}
    local function collect(items)
        local keys = {}
        for i, item in ipairs(items) do
            keys[i] = item.key
            local fields = {}
            for j, name in ipairs(fingerprintFields) do
                local value = tostring(item[name] or "")
                fields[j] = #value .. ":" .. value
            end
            rows[#rows+1] = md5Hex(table.concat(fields))
        end
        return uniqueKeys(keys)
    end
    local ann_keys, bm_keys = collect(highlights), collect(bookmarks)
    table.sort(rows)
    return md5Hex(table.concat(rows)), ann_keys, bm_keys
end

-- A progress/ownership tag alone never authorizes deletions. Older successful
-- exchanges saved both key arrays, but not a fingerprint.
local function hasAnnotationBaseline(marker)
    return marker and type(marker.annotation_keys) == "table" and type(marker.bookmark_keys) == "table"
end

local function readableAnnotations(items)
    if type(items) ~= "table" then return false end
    local count, size = 0, #items
    for index, item in pairs(items) do
        if type(index) ~= "number" or index < 1 or index > size or index % 1 ~= 0
            or not (isHighlightItem(item) or getBookmarkPos(item)) then return false end
        count = count + 1
    end
    return count == size
end

function SpineSync:syncCurrentDocument(opts)
    opts = opts or {}
    local doc_hash = self:getDocumentHash()
    if not doc_hash then
        return false, "no_document"
    end

    local ok, result, status = self:syncAnnotations(doc_hash, self.ui.doc_settings, self:getLocalAnnotationsList(), opts)
    if ok and result.matched and not opts.upload_only then self._last_sync_by_doc[doc_hash] = os.time() end
    return ok, result, status
end

function SpineSync:syncAnnotations(doc_hash, ds, annotations, opts, filepath)
    if not self:ownsSidecar(ds, doc_hash) then return false, "foreign_sidecar" end
    local active = not filepath
    local doc_state = ds:readSetting("spine_sync") or {}
    local local_ann, local_bm = self:extractLocalPayload(annotations)
    if opts.upload_only and #local_ann + #local_bm == 0 then return true, { skipped = true } end
    -- A missing setting is not an intentional empty list, even if a marker
    -- survived. A backfill never sends deletion keys or advances this baseline.
    local known = not opts.upload_only and hasAnnotationBaseline(doc_state)
        and readableAnnotations(ds:readSetting("annotations")) and readableAnnotations(annotations)
        and doc_state or {}

    local payload = {
        device_id = self:getDeviceID(),
        known_annotation_keys = jsonArrayOrNil(uniqueKeys(known.annotation_keys)),
        annotations = jsonArrayOrNil(local_ann),
        known_bookmark_keys = jsonArrayOrNil(uniqueKeys(known.bookmark_keys)),
        bookmarks = jsonArrayOrNil(local_bm),
    }

    local url = self:getServerURL() .. "/api/v1/koreader/sync/" .. doc_hash
    local status, resp, err = self:httpRequest("POST", url, payload, opts.timeout or 15)
    if status == 401 or status == 403 then
        return false, "Authentication failed (HTTP " .. tostring(status) .. ")", status
    end
    if err then
        return false, err
    end
    if status ~= 200 or type(resp) ~= "table" then
        return false, "Sync failed (HTTP " .. tostring(status) .. ")"
    end

    if resp.matched == false and not opts.upload_only then
        logger.dbg("SpineSync: document not matched in Spine library:", doc_hash)
        return true, { matched = false }
    end
    if resp.matched ~= true or (resp.document ~= nil and
        (type(resp.document) ~= "string" or resp.document:lower() ~= doc_hash)) then
        return false, "Unmatched book or invalid annotation receipt"
    end
    if opts.upload_only then
        return true, { matched = true, uploaded_annotations = #local_ann, uploaded_bookmarks = #local_bm }
    end

    -- applyRemoteChanges mutates items as well as the array. Stage both so a
    -- failed flush leaves the reader and its last durable baseline untouched.
    local staged = {}
    for i, item in ipairs(annotations) do
        staged[i] = {}
        for k, v in pairs(item) do staged[i][k] = v end
    end
    local changed, stats = self:applyRemoteChanges(staged, resp)
    local marker = {
        scope = self.scope, document = doc_hash,
        revision = tonumber(resp.latest_revision) or opts.revision or doc_state.revision,
    }
    local changes = { annotations = changed and staged or annotations, spine_sync = marker }
    if changed then
        local reader = active and self.ui.annotation
        if reader and type(reader.updateAnnotations) == "function" then
            -- ReaderAnnotation updates self.annotations in place. Compute local
            -- pages and order on the staged copy before publishing either one.
            local pending = setmetatable({ annotations = staged }, { __index = reader })
            local ok, update_err = pcall(reader.updateAnnotations, pending, true, true)
            if not ok then
                logger.warn("SpineSync: could not update annotations:", update_err)
                return false, "Could not update annotations"
            end
        else
            changes.annotations_externally_modified = true
        end
    end
    -- Record the winner after KOReader has recomputed page metadata. Publish
    -- content, keys and fingerprint together or retry from the old baseline.
    local final_ann, final_bm = local_ann, local_bm
    if changed then final_ann, final_bm = self:extractLocalPayload(staged) end
    marker.annotation_fingerprint, marker.annotation_keys, marker.bookmark_keys = annotationSnapshot(final_ann, final_bm)
    if not persistSettings(ds, changes) then
        return false, "Could not save annotations"
    end
    if changed then
        if active then self:refreshLocalAnnotations(staged, not opts.closing) end
        pcall(refreshAnnotationCounts, self.ui, ds, doc_hash, staged, filepath)
    end

    stats.matched = true
    stats.uploaded_annotations = #local_ann
    stats.uploaded_bookmarks = #local_bm
    return true, stats
end

-- In-Progress Books Background Sweep

function SpineSync:getFilePartialMD5(filepath, doc_settings, hash_cache)
    local size, mtime = getFileStat(filepath)
    if not size then
        return nil, false
    end

    local cached = hash_cache[filepath]
    if type(cached) == "table"
        and type(cached.hash) == "string"
        and #cached.hash == 32
        and cached.size == size
        and cached.mtime == mtime
    then
        return cached.hash, false
    end

    local digest = nil
    if util and type(util.partialMD5) == "function" then
        local ok, d = pcall(util.partialMD5, filepath)
        if ok and type(d) == "string" and #d == 32 and d:match("^[0-9a-fA-F]+$") then
            digest = d:lower()
        end
    end
    if not digest and doc_settings and type(doc_settings.readSetting) == "function" then
        local saved = doc_settings:readSetting("partial_md5_checksum")
        if type(saved) == "string" and #saved == 32 and saved:match("^[0-9a-fA-F]+$") then
            digest = saved:lower()
        end
    end
    if not digest then
        return nil, false
    end

    hash_cache[filepath] = {
        size = size,
        mtime = mtime,
        hash = digest,
    }
    return digest, true
end

local function checksumMatches(ds, hash)
    local saved = ds:readSetting("partial_md5_checksum")
    return saved == nil or (type(saved) == "string" and saved:lower() == hash)
end

function SpineSync:syncClosedBookAnnotations(filepath, doc_hash, doc_settings, opts)
    opts = opts or {}
    if not doc_settings then
        if not DocSettings or type(DocSettings.open) ~= "function" then
            return false, "no_docsettings"
        end
        local ok_ds, ds = pcall(DocSettings.open, DocSettings, filepath)
        if not ok_ds or not ds then
            return false, "open_docsettings_failed"
        end
        doc_settings = ds
    end

    -- Recheck the actual file before sending keys: a same-size replacement
    -- can have the same mtime as the cached book.
    if not checksumMatches(doc_settings, doc_hash) or self:getFilePartialMD5(filepath, nil, {}) ~= doc_hash then
        return false, "document_mismatch"
    end
    local ok, annotations = pcall(doc_settings.readSetting, doc_settings, "annotations")
    if not ok or (annotations ~= nil and (type(annotations) ~= "table"
        or (not opts.upload_only and not readableAnnotations(annotations)))) then
        return false, "unreadable_annotations"
    end
    return self:syncAnnotations(doc_hash, doc_settings, annotations or {}, opts, filepath)
end

function SpineSync:applyClosedProgress(ds, hash, remote, seeding)
    if not self:ownsSidecar(ds, hash) or summaryKey(ds) then return false end
    local ts = tonumber(remote.timestamp) or 0
    local last_ts = self:getProgressTimestamp(hash)
    local local_xp = ds:readSetting("last_xpointer")
    local local_pct = clampPercentage(ds:readSetting("percent_finished"))
    -- Only the verified winner of this specific turn can predate it.
    -- Empty replacement sidecars may also reuse an acknowledged seed.
    if ts <= last_ts then
        local saved = self:getProgressState(hash)
        local winner = saved.pending and saved.pending.winner == remote
        if self._dirty_progress_by_doc[hash] and self._dirty_progress_by_doc[hash] ~= saved.pending then return false end
        if not winner and (not seeding or local_xp or local_pct > 0 or ts < last_ts or saved.dirty) then return false end
    end
    local xp = type(remote.progress) == "string" and remote.progress:match("^[/#].*") or nil
    local pct = tonumber(remote.percentage) and clampPercentage(remote.percentage) or nil
    if not xp and not (seeding and pct and pct > 0) then return false end
    if pct and isRegressionGuardTriggered(local_pct, pct) then return false end
    local marker = ds:readSetting("spine_sync") or { scope = self.scope, document = hash }
    local seed = percentageSeed(ds)
    if seed and seed.timestamp > ts then return false end
    if not xp then
        -- percent_finished is display metadata, not a KOReader opening
        -- position. Wait for a live reader before acknowledging this seed.
        if self:getProgressState(hash).dirty or self._dirty_progress_by_doc[hash] then return false end
        return persistSettings(ds, {
            spine_sync = marker,
            spine_progress_seed = { timestamp = ts, percentage = pct, device = remote.device },
        })
    end
    local changes = { spine_sync = marker, last_xpointer = xp, percent_finished = pct }
    if seed then changes.spine_progress_seed = false end
    if not persistSettings(ds, changes) then
        logger.warn("SpineSync: could not save closed book progress:", hash)
        return false
    end
    self:saveProgressState(hash, ts, xp, pct or local_pct)
    return xp ~= local_xp or (pct and math.abs(pct - local_pct) >= PROGRESS_DIFF_THRESHOLD)
end

local function localAnnotationsChanged(self, ds)
    local items = ds:readSetting("annotations")
    if not readableAnnotations(items) then return false end
    local marker = ds:readSetting("spine_sync")
    if not hasAnnotationBaseline(marker) then return #items > 0 end
    if not marker.annotation_fingerprint then
        -- Reconcile nonempty legacy baselines once: matching keys alone
        -- cannot distinguish an offline edit from unchanged text.
        return #items > 0 or #marker.annotation_keys > 0 or #marker.bookmark_keys > 0
    end
    return marker.annotation_fingerprint ~= annotationSnapshot(self:extractLocalPayload(items))
end

function SpineSync:syncInProgressBooks(opts)
    opts = opts or {}
    if not DocSettings or type(DocSettings.open) ~= "function" then
        return true, { checked = 0, updated_progress = 0, updated_annotations = 0 }
    end

    local ok_rh, ReadHistory = pcall(require, "readhistory")
    if not ok_rh or type(ReadHistory) ~= "table" or type(ReadHistory.hist) ~= "table" then
        return true, { checked = 0, updated_progress = 0, updated_annotations = 0 }
    end

    local active_file = self:hasActiveDocument() and self.ui.document.file or nil
    local hash_cache = self:getHashCache()
    local hash_cache_dirty = false
    local seen_files = {}
    local candidates = {}
    local doc_hashes = {}
    local seen_hashes = {}

    local function consider(filepath)
        if not getFileStat(filepath) then return end
        local ds = DocSettings:open(filepath)
        if not ds then return end
        local hash, cache_updated = self:getFilePartialMD5(filepath, ds, hash_cache)
        hash_cache_dirty = hash_cache_dirty or cache_updated
        if not hash or seen_hashes[hash] then return end
        if not checksumMatches(ds, hash) or not self:ownsSidecar(ds, hash) then
            self._blocked_stats[hash] = true
            return
        end
        local dirty = localAnnotationsChanged(self, ds)
        local marked = summaryKey(ds)
        if marked and not dirty then return end
        seen_hashes[hash] = true
        candidates[#candidates+1] = {
            filepath = filepath, hash = hash, doc_settings = ds, dirty = dirty, marked = marked,
        }
        doc_hashes[#doc_hashes+1] = hash
    end

    for index, entry in ipairs(ReadHistory.hist) do
        if #candidates >= MAX_IN_PROGRESS_BOOKS or index > MAX_IN_PROGRESS_BOOKS * 3 then
            break
        end
        local filepath = type(entry) == "table" and entry.file or nil
        if type(filepath) == "string"
            and filepath ~= ""
            and filepath ~= active_file
            and not seen_files[filepath]
            and filepath:lower():match("%.epub$")
        then
            seen_files[filepath] = true
            local ok, err = pcall(consider, filepath)
            if not ok then logger.warn("SpineSync: skipping unreadable sidecar:", filepath, err) end
        end
    end

    if hash_cache_dirty then
        self:saveHashCache(hash_cache)
    end

    if #candidates == 0 then
        return true, { checked = 0, updated_progress = 0, updated_annotations = 0 }
    end

    local url = self:getServerURL() .. "/api/v1/koreader/sync/batch"
    local payload = {
        documents = jsonArrayOrNil(doc_hashes),
    }
    local status, resp, err = self:httpRequest("POST", url, payload, opts.timeout or 10)
    if err then
        return false, err
    end
    if status == 401 or status == 403 then
        return false, "Authentication failed (HTTP " .. tostring(status) .. ")"
    end
    if status ~= 200 or type(resp) ~= "table" then
        return false, "Batch sync failed (HTTP " .. tostring(status) .. ")"
    end

    local books_by_hash = {}
    if type(resp.books) == "table" then
        if #resp.books > 0 then
            for _, item in ipairs(resp.books) do
                if type(item) == "table" and type(item.document) == "string" then
                    books_by_hash[item.document:lower()] = item
                end
            end
        else
            for k, item in pairs(resp.books) do
                if type(k) == "string" and type(item) == "table" then
                    books_by_hash[k:lower()] = item
                end
            end
        end
    end

    local updated_progress = 0
    local updated_annotations = 0
    local pending = {}

    for _, cand in ipairs(candidates) do
        local remote = books_by_hash[cand.hash]
        if type(remote) == "table" then
            -- A failed or deferred retry still owns its turn. Do not let the
            -- automatic batch bypass rejection handling or confirmation.
            if not cand.marked and not (opts.auto and self:getProgressState(cand.hash).dirty)
                and self:applyClosedProgress(cand.doc_settings, cand.hash, remote) then
                updated_progress = updated_progress + 1
            end

            local remote_rev = tonumber(remote.latest_revision) or 0
            local marker = cand.doc_settings:readSetting("spine_sync")
            local last_rev = marker and tonumber(marker.revision) or 0
            if remote.matched ~= false and (cand.dirty or remote_rev > last_rev) then
                cand.revision = math.max(last_rev, remote_rev)
                pending[#pending+1] = cand
            end
        end
    end

    -- A wake must not replay an entire library of legacy markers. Rotate
    -- past failed requests too, without limiting the manual sweep.
    local cursor = self.state_prefix .. "annotation_after"
    local start, limit = 1, #pending
    if opts.auto and limit > MAX_WAKE_ANNOTATION_SYNCS then
        limit = MAX_WAKE_ANNOTATION_SYNCS
        local after = self.state:readSetting(cursor)
        for i, cand in ipairs(pending) do
            if cand.hash == after then start = i % #pending + 1 end
        end
        self.state:saveSetting(cursor, pending[(start + limit - 2) % #pending + 1].hash)
        self.state:flush()
    end
    for i = 0, limit - 1 do
        local cand = pending[(start + i - 1) % #pending + 1]
        local ok_ann, result = self:syncClosedBookAnnotations(cand.filepath, cand.hash, cand.doc_settings,
            { timeout = opts.auto and 3 or opts.timeout or 10, revision = cand.revision })
        if ok_ann and result.matched then
            updated_annotations = updated_annotations + 1
        elseif not ok_ann then
            logger.warn("SpineSync: closed book annotation sync failed:", cand.filepath, result)
        end
    end

    return true, {
        checked = #candidates,
        updated_progress = updated_progress,
        updated_annotations = updated_annotations,
    }
end

-- Local Book Index, Safe Download & Shelf Auto-Sync

function SpineSync:buildLocalBookIndex()
    local download_dir = self:getDownloadDir()
    local hash_cache = self:getHashCache()
    local hash_cache_dirty = false
    local by_hash = {}
    local by_filename = {}
    local indexed_files = {}

    if lfs and type(lfs.dir) == "function" and type(lfs.attributes) == "function" then
        local ok_attr, mode = pcall(lfs.attributes, download_dir, "mode")
        if ok_attr and mode == "directory" then
            local ok_iter, iter, dir_obj, init_var = pcall(lfs.dir, download_dir)
            if ok_iter and iter then
                for entry in iter, dir_obj, init_var do
                    if entry ~= "." and entry ~= ".." and entry:lower():match("%.epub$") then
                        local filepath = download_dir .. "/" .. entry
                        local size = getFileStat(filepath)
                        if size then
                            indexed_files[filepath] = true
                            by_filename[entry:lower()] = filepath
                            local hash, cache_updated = self:getFilePartialMD5(filepath, nil, hash_cache)
                            if cache_updated then
                                hash_cache_dirty = true
                            end
                            if hash then
                                by_hash[hash] = filepath
                            end
                        end
                    end
                end
            end
        end
    end

    local ReadHistory = loadOptionalModule("readhistory")
    if type(ReadHistory) == "table" and type(ReadHistory.hist) == "table" then
        for idx, entry in ipairs(ReadHistory.hist) do
            local filepath = type(entry) == "table" and entry.file or nil
            if type(filepath) == "string"
                and filepath ~= ""
                and not indexed_files[filepath]
                and filepath:lower():match("%.epub$")
            then
                local size = getFileStat(filepath)
                if size then
                    indexed_files[filepath] = true
                    local hash, cache_updated = self:getFilePartialMD5(filepath, nil, hash_cache)
                    if not hash and DocSettings and type(DocSettings.open) == "function" then
                        local ok_ds, ds = pcall(DocSettings.open, DocSettings, filepath)
                        if ok_ds and ds then
                            hash, cache_updated = self:getFilePartialMD5(filepath, ds, hash_cache)
                        end
                    end
                    if cache_updated then
                        hash_cache_dirty = true
                    end
                    if hash and not by_hash[hash] then
                        by_hash[hash] = filepath
                    end
                end
            end
        end
    end

    if hash_cache_dirty then
        self:saveHashCache(hash_cache)
    end

    return {
        by_hash = by_hash,
        by_filename = by_filename,
        download_dir = download_dir,
    }
end

local function bookDigest(book)
    local digest = book.partial_md5
    if type(digest) == "string" and #digest == 32 and digest:match("^%x+$") then return digest:lower() end
end

function SpineSync:findLocalBook(book, local_index)
    if type(book) ~= "table" then
        return nil
    end
    local idx = local_index or self:buildLocalBookIndex()

    local digest = bookDigest(book)
    if book.partial_md5 and book.partial_md5 ~= "" and not digest then return nil end
    local expected_size = tonumber(book.size_bytes)
    local function matches(path)
        local size = getFileStat(path)
        if not size or size <= 0 or (expected_size and expected_size ~= size) then return false end
        -- The index is only a hint: the file may have been replaced since
        -- indexing, even with the same size and mtime.
        return not digest or self:getFilePartialMD5(path, nil, {}) == digest
    end
    local by_h = digest and idx.by_hash and idx.by_hash[digest]
    if by_h and matches(by_h) then return by_h end

    local fname = sanitizeFilename(book.file_name, book.id)
    local by_f = idx.by_filename and idx.by_filename[fname:lower()]
    if by_f and matches(by_f) then
        return by_f
    end

    local download_dir = (idx and idx.download_dir) or self:getDownloadDir()
    local direct_path = download_dir .. "/" .. fname
    if matches(direct_path) then
        if idx and idx.by_filename then
            idx.by_filename[fname:lower()] = direct_path
        end
        return direct_path
    end

    return nil
end

function SpineSync:seedDownloadedBookState(dest_path, book, opts)
    opts = opts or {}
    if type(dest_path) ~= "string" or dest_path == "" or type(book) ~= "table" then
        return
    end

    local hash = bookDigest(book)
    if not DocSettings or not hash then return end
    local ok_ds, ds = pcall(DocSettings.open, DocSettings, dest_path)
    if not ok_ds or not ds or not self:ownsSidecar(ds, hash) then return end
    self:applyClosedProgress(ds, hash, book, true)
    local latest_rev = tonumber(book.latest_revision) or 0
    if latest_rev > 0 then
        local ok_ann, ann_err = self:syncClosedBookAnnotations(
            dest_path,
            hash,
            ds,
            { timeout = opts.ann_timeout or 10, revision = latest_rev }
        )
        if not ok_ann then
            logger.warn("SpineSync: pre-seed annotation sync failed:", dest_path, ann_err)
        end
    end
end

function SpineSync:downloadBookToDevice(book, local_index, opts)
    opts = opts or {}
    if type(book) ~= "table" or type(book.id) ~= "string" or book.id == "" then
        return nil, false, "Invalid book metadata"
    end

    local idx = local_index or self:buildLocalBookIndex()
    local existing = self:findLocalBook(book, idx)
    if existing then
        return existing, false, nil
    end

    local expected = bookDigest(book)
    if not expected then return nil, false, "Missing or invalid book checksum" end
    local download_dir = (idx and idx.download_dir) or self:getDownloadDir()
    local ok_dir, dir_err = ensureDir(download_dir)
    if not ok_dir then
        return nil, false, "Could not create download folder: " .. tostring(dir_err)
    end

    local function occupied(name)
        local path = download_dir .. "/" .. name
        local indexed = idx.by_filename and idx.by_filename[name:lower()]
        return (indexed and getFileStat(indexed)) or lfs.attributes(path, "mode")
            or lfs.attributes(path:sub(1, -6) .. ".sdr", "mode")
    end
    local filename = sanitizeFilename(book.file_name, book.id)
    if occupied(filename) then
        filename = filename:sub(1, -6) .. " (" .. expected .. ").epub"
        local alternate = download_dir .. "/" .. filename
        if occupied(filename) then
            if self:getFilePartialMD5(alternate, nil, {}) == expected
                and (not book.size_bytes or getFileStat(alternate) == tonumber(book.size_bytes)) then
                return alternate, false, nil
            end
            return nil, false, "Book edition filename already in use"
        end
    end

    local dest_path = download_dir .. "/" .. filename
    local part_path = dest_path .. ".part"
    local url = self:getServerURL() .. "/api/v1/koreader/books/" .. urlEncode(book.id) .. "/download"
    local dl_status, dl_err = self:httpDownloadFile(url, part_path, opts.timeout)
    if dl_err or dl_status ~= 200 then
        pcall(os.remove, part_path)
        return nil, false, dl_err or "Download failed"
    end

    -- Never derive the cache entry from server metadata. Hash the staged
    -- bytes without a sidecar or a stale cache entry for a previous attempt.
    local staged = {}
    local computed_hash = self:getFilePartialMD5(part_path, nil, staged)
    local stat = staged[part_path]
    if computed_hash ~= expected or not stat or stat.size <= 0
        or (book.size_bytes and tonumber(book.size_bytes) ~= stat.size) then
        pcall(os.remove, part_path)
        return nil, false, "Downloaded book failed checksum or size verification"
    end
    if occupied(filename) then
        pcall(os.remove, part_path)
        return nil, false, "Book destination changed during download"
    end
    local ok_ren, ren_err = os.rename(part_path, dest_path)
    if not ok_ren then
        pcall(os.remove, part_path)
        return nil, false, "Failed to finalize downloaded file: " .. tostring(ren_err)
    end

    local hash_cache = self:getHashCache()
    hash_cache[dest_path] = stat
    self:saveHashCache(hash_cache)
    idx.by_filename = idx.by_filename or {}
    idx.by_hash = idx.by_hash or {}
    idx.by_filename[filename:lower()] = dest_path
    idx.by_hash[computed_hash] = dest_path

    self:seedDownloadedBookState(dest_path, book, opts)

    return dest_path, true, nil
end

function SpineSync:fetchAllBooksForSync(timeout)
    local req_timeout = timeout or 20
    local all_books = {}
    local offset = 0

    for unused_page = 1, ALL_BOOKS_SYNC_MAX_PAGES do
        if not self:isOnline() then
            return nil, "Wi-Fi disconnected"
        end

        local url = self:getServerURL()
            .. "/api/v1/koreader/books?sort=recent&limit="
            .. tostring(ALL_BOOKS_SYNC_PAGE_LIMIT)
            .. "&offset="
            .. tostring(offset)
        local status, resp, err = self:httpRequest("GET", url, nil, req_timeout)
        if err then
            return nil, tostring(err)
        end
        if status == 401 or status == 403 then
            return nil, "Authentication failed (HTTP " .. tostring(status) .. ")", status
        end
        if status ~= 200 or type(resp) ~= "table" then
            return nil, "Failed to list books (HTTP " .. tostring(status) .. ")", status
        end

        local page_books = type(resp.books) == "table" and resp.books or {}
        local page_count = #page_books
        for unused_idx, book in ipairs(page_books) do
            if type(book) == "table" then
                table.insert(all_books, book)
            end
        end

        if page_count == 0 then
            break
        end

        local total = tonumber(resp.total)
        if total ~= nil and (offset + page_count) >= total then
            break
        end
        if total == nil and page_count < ALL_BOOKS_SYNC_PAGE_LIMIT then
            break
        end

        offset = offset + page_count
    end

    return all_books, nil
end

function SpineSync:syncShelfToDevice(opts)
    opts = opts or {}
    local interactive = opts.interactive == true
    local raw_slug = type(opts.slug) == "string" and trim(opts.slug) or ""
    local slug = raw_slug ~= "" and raw_slug or self:getSyncShelfSlug()
    local is_all_books = isAllBooksSyncTarget(slug)
    local label_override = type(opts.label) == "string" and trim(opts.label) or ""
    local fallback_label = label_override
    if fallback_label == "" then
        if raw_slug ~= "" then
            fallback_label = is_all_books and _("All Books") or slug
        else
            fallback_label = self:getSyncShelfDisplayLabel()
        end
    end

    if self._shelf_sync_in_progress then
        if interactive then
            UIManager:show(InfoMessage:new{
                text = is_all_books
                    and _("Spine library sync is already in progress.")
                    or _("Spine shelf sync is already in progress."),
                timeout = 2,
            })
        end
        return false, "in_progress"
    end

    if not self:isConfigured() then
        if interactive then
            UIManager:show(InfoMessage:new{
                text = _("Please configure Server URL, Username, and Sync Password first."),
                timeout = 4,
            })
        end
        return false, "not_configured"
    end

    -- Strictly never enable Wi-Fi for shelf/library sync.
    if not self:isOnline() then
        if interactive then
            UIManager:show(InfoMessage:new{
                text = is_all_books
                    and _("Wi-Fi is off. Connect to Wi-Fi to sync your Spine library.")
                    or _("Wi-Fi is off. Connect to Wi-Fi to sync your Spine shelf."),
                timeout = 3,
            })
        end
        return false, "offline"
    end

    if not interactive and opts.debounce and opts.debounce > 0 then
        local now = os.time()
        if (now - (self._last_shelf_sync_ts or 0)) < opts.debounce then
            return true, { skipped = true, reason = "debounced" }
        end
    end

    self._shelf_sync_in_progress = true
    local ret_ok, ret_val = false, nil

    local ok_run, run_err = pcall(function()
        local shelf_name
        local books

        if is_all_books then
            local fetched_books, fetch_err, fetch_status = self:fetchAllBooksForSync(opts.timeout or 20)
            if fetch_err or type(fetched_books) ~= "table" then
                if fetch_status == 401 or fetch_status == 403 then
                    if interactive then
                        UIManager:show(InfoMessage:new{
                            text = _("Authentication failed. Check your username and sync password."),
                            timeout = 4,
                        })
                    else
                        logger.warn("SpineSync: library sync auth failed (HTTP " .. tostring(fetch_status) .. ")")
                    end
                else
                    if interactive then
                        UIManager:show(InfoMessage:new{
                            text = _("Spine library sync failed: ") .. tostring(fetch_err or "unknown error"),
                            timeout = 4,
                        })
                    else
                        logger.warn("SpineSync: library sync failed:", fetch_err)
                    end
                end
                ret_ok, ret_val = false, fetch_err or "Library sync failed"
                return
            end
            shelf_name = _("All Books")
            books = fetched_books
        else
            local url = self:getServerURL() .. "/api/v1/koreader/shelves/" .. urlEncode(slug)
            local status, resp, err = self:httpRequest("GET", url, nil, opts.timeout or 15)

            if err then
                if interactive then
                    UIManager:show(InfoMessage:new{
                        text = _("Spine shelf sync failed: ") .. tostring(err),
                        timeout = 4,
                    })
                else
                    logger.warn("SpineSync: shelf sync failed:", slug, err)
                end
                ret_ok, ret_val = false, err
                return
            end

            if status == 404 then
                self._last_shelf_sync_ts = os.time()
                if interactive then
                    UIManager:show(InfoMessage:new{
                        text = "Shelf '" .. slug .. "' not found in Spine.\n"
                            .. "Create a shelf named 'Kobo' in the Spine web UI, or tap 'Choose sync shelf' in the menu.",
                        timeout = 6,
                    })
                else
                    logger.info("SpineSync: sync shelf not found in Spine:", slug)
                end
                ret_ok, ret_val = false, "not_found"
                return
            end

            if status == 401 or status == 403 then
                if interactive then
                    UIManager:show(InfoMessage:new{
                        text = _("Authentication failed. Check your username and sync password."),
                        timeout = 4,
                    })
                else
                    logger.warn("SpineSync: shelf sync auth failed (HTTP " .. tostring(status) .. ")")
                end
                ret_ok, ret_val = false, "Authentication failed (HTTP " .. tostring(status) .. ")"
                return
            end

            if status ~= 200 or type(resp) ~= "table" then
                if interactive then
                    UIManager:show(InfoMessage:new{
                        text = string.format(_("Spine shelf sync failed (HTTP %s)."), tostring(status)),
                        timeout = 4,
                    })
                else
                    logger.warn("SpineSync: shelf sync unexpected status:", status)
                end
                ret_ok, ret_val = false, "Shelf sync failed (HTTP " .. tostring(status) .. ")"
                return
            end

            shelf_name = (type(resp.shelf) == "table" and type(resp.shelf.name) == "string" and resp.shelf.name ~= "")
                and resp.shelf.name
                or (fallback_label ~= "" and fallback_label or slug)
            books = type(resp.books) == "table" and resp.books or {}
        end

        local local_index = self:buildLocalBookIndex()

        local downloaded = 0
        local already_present = 0
        local failed = 0
        local last_err = nil

        for idx, book in ipairs(books) do
            if not self:isOnline() then
                failed = failed + 1
                last_err = "Wi-Fi disconnected"
                break
            end
            local dl_path, did_download, dl_err = self:downloadBookToDevice(book, local_index, {
                timeout = opts.download_timeout or DOWNLOAD_HTTP_TIMEOUT,
            })
            if dl_err or not dl_path then
                failed = failed + 1
                last_err = dl_err
                logger.warn("SpineSync: shelf book download failed:", book.title or book.id, dl_err)
            elseif did_download then
                downloaded = downloaded + 1
            else
                already_present = already_present + 1
            end
        end

        self._last_shelf_sync_ts = os.time()

        local summary = {
            shelf_name = shelf_name,
            downloaded = downloaded,
            already_present = already_present,
            failed = failed,
        }

        if interactive then
            local msg
            if is_all_books then
                msg = string.format(
                    _("Spine library (%s): downloaded %d new book(s), %d already on device."),
                    shelf_name,
                    downloaded,
                    already_present
                )
            else
                msg = string.format(
                    _("Spine shelf '%s': downloaded %d new book(s), %d already on device."),
                    shelf_name,
                    downloaded,
                    already_present
                )
            end
            if failed > 0 then
                msg = msg .. string.format(_("\n%d failed (%s)."), failed, tostring(last_err or "error"))
            end
            UIManager:show(InfoMessage:new{
                text = msg,
                timeout = failed > 0 and 5 or 3,
            })
        elseif downloaded > 0 then
            UIManager:show(InfoMessage:new{
                text = string.format(_("Spine: downloaded %d new book(s) from '%s'."), downloaded, shelf_name),
                timeout = 2,
            })
        end

        ret_ok, ret_val = true, summary
    end)

    self._shelf_sync_in_progress = false

    if not ok_run then
        logger.warn("SpineSync: unexpected error during shelf sync:", run_err)
        if interactive then
            UIManager:show(InfoMessage:new{
                text = _("Spine shelf sync error: ") .. tostring(run_err),
                timeout = 4,
            })
        end
        return false, run_err
    end

    return ret_ok, ret_val
end

function SpineSync:showManualSyncShelfDialog()
    local InputDialog = loadOptionalModule("ui/widget/inputdialog")
    if not InputDialog then
        UIManager:show(InfoMessage:new{
            text = _("Input dialog is unavailable."),
            timeout = 3,
        })
        return
    end
    local dialog
    dialog = InputDialog:new{
        title = _("Sync Shelf Slug or ID"),
        input = self:getSyncShelfSlug(),
        input_hint = _("e.g. kobo or __all__ for entire library"),
        buttons = {
            {
                {
                    text = _("All Books (entire library)"),
                    callback = function()
                        self.settings:saveSetting("sync_shelf_slug", ALL_BOOKS_SHELF_SLUG)
                        self.settings:saveSetting("sync_shelf_label", "All Books")
                        self.settings:flush()
                        UIManager:close(dialog)
                        UIManager:show(InfoMessage:new{
                            text = _("Sync target set to All Books (entire library)."),
                            timeout = 2,
                        })
                    end,
                },
            },
            {
                {
                    text = _("Cancel"),
                    id = "close",
                    callback = function()
                        UIManager:close(dialog)
                    end,
                },
                {
                    text = _("Save"),
                    is_enter_default = true,
                    callback = function()
                        local val = trim(dialog:getInputText() or "")
                        if val == "" then
                            val = DEFAULT_SYNC_SHELF_SLUG
                        end
                        if isAllBooksSyncTarget(val) then
                            self.settings:saveSetting("sync_shelf_slug", ALL_BOOKS_SHELF_SLUG)
                            self.settings:saveSetting("sync_shelf_label", "All Books")
                            self.settings:flush()
                            UIManager:close(dialog)
                            UIManager:show(InfoMessage:new{
                                text = _("Sync target set to All Books (entire library)."),
                                timeout = 2,
                            })
                            return
                        end
                        self.settings:saveSetting("sync_shelf_slug", val)
                        self.settings:saveSetting("sync_shelf_label", val)
                        self.settings:flush()
                        UIManager:close(dialog)
                        UIManager:show(InfoMessage:new{
                            text = string.format(_("Sync shelf set to '%s'."), val),
                            timeout = 2,
                        })
                    end,
                },
            },
        },
    }
    UIManager:show(dialog)
    if type(dialog.onShowKeyboard) == "function" then
        dialog:onShowKeyboard()
    end
end

function SpineSync:showChooseSyncShelfDialog()
    if not self:isConfigured() or not self:isOnline() then
        self:showManualSyncShelfDialog()
        return
    end

    local Menu = loadOptionalModule("ui/widget/menu")
    if not Menu then
        self:showManualSyncShelfDialog()
        return
    end

    local url = self:getServerURL() .. "/api/v1/koreader/shelves"
    local status, resp, err = self:httpRequest("GET", url, nil, 15)
    if err or status ~= 200 or type(resp) ~= "table" or type(resp.shelves) ~= "table" then
        self:showManualSyncShelfDialog()
        return
    end

    local shelves = resp.shelves
    local slug_counts = {}
    for unused_idx, sh in ipairs(shelves) do
        if type(sh) == "table" and type(sh.slug) == "string" and sh.slug ~= "" then
            slug_counts[sh.slug] = (slug_counts[sh.slug] or 0) + 1
        end
    end

    local current_slug = self:getSyncShelfSlug()
    local is_all_current = isAllBooksSyncTarget(current_slug)
    local picker_menu
    local items = {}

    table.insert(items, {
        text = _("All Books (entire library)"),
        mandatory = is_all_current and _("[Current]") or _("Full library"),
        checked = is_all_current,
        callback = function()
            self.settings:saveSetting("sync_shelf_slug", ALL_BOOKS_SHELF_SLUG)
            self.settings:saveSetting("sync_shelf_label", "All Books")
            self.settings:flush()
            if picker_menu then
                pcall(UIManager.close, UIManager, picker_menu)
            end
            UIManager:show(InfoMessage:new{
                text = _("Sync target set to All Books (entire library)."),
                timeout = 2,
            })
        end,
    })

    for unused_idx, sh in ipairs(shelves) do
        if type(sh) == "table" then
            local name = trim(sh.name or sh.slug or sh.id or "")
            local slug = trim(sh.slug or "")
            local sh_id = trim(sh.id or "")
            local is_shared = sh.is_shared == true
            local label = is_shared and (name .. " (shared)") or name
            local target = slug
            if (is_shared and slug ~= "" and (slug_counts[slug] or 0) > 1) or target == "" then
                target = sh_id
            end
            local count = tonumber(sh.book_count) or 0
            if target ~= "" then
                local is_current = (not is_all_current) and (target == current_slug or (sh_id ~= "" and sh_id == current_slug))
                local mandatory_text = string.format(_("%d book(s)"), count)
                if is_current then
                    mandatory_text = _("[Current] ") .. mandatory_text
                end
                table.insert(items, {
                    text = label,
                    mandatory = mandatory_text,
                    checked = is_current,
                    callback = function()
                        self.settings:saveSetting("sync_shelf_slug", target)
                        self.settings:saveSetting("sync_shelf_label", is_shared and label or (slug ~= "" and slug or label))
                        self.settings:flush()
                        if picker_menu then
                            pcall(UIManager.close, UIManager, picker_menu)
                        end
                        UIManager:show(InfoMessage:new{
                            text = string.format(_("Sync shelf set to '%s'."), label),
                            timeout = 2,
                        })
                    end,
                })
            end
        end
    end

    table.insert(items, {
        text = _("Enter shelf slug manually..."),
        callback = function()
            if picker_menu then
                pcall(UIManager.close, UIManager, picker_menu)
            end
            self:showManualSyncShelfDialog()
        end,
    })

    picker_menu = Menu:new{
        title = _("Choose Sync Shelf"),
        item_table = items,
        is_borderless = true,
        is_popout = false,
        covers_fullscreen = true,
        close_callback = function()
            UIManager:close(picker_menu)
        end,
    }
    UIManager:show(picker_menu)
end

function SpineSync:showDownloadDirDialog()
    local InputDialog = loadOptionalModule("ui/widget/inputdialog")
    if not InputDialog then
        UIManager:show(InfoMessage:new{
            text = _("Input dialog is unavailable."),
            timeout = 3,
        })
        return
    end
    local dialog
    dialog = InputDialog:new{
        title = _("Spine Download Folder"),
        input = self:getDownloadDir(),
        input_hint = getDefaultDownloadDir(),
        buttons = {
            {
                {
                    text = _("Cancel"),
                    id = "close",
                    callback = function()
                        UIManager:close(dialog)
                    end,
                },
                {
                    text = _("Save"),
                    is_enter_default = true,
                    callback = function()
                        local dir = normalizeDirPath(dialog:getInputText() or "")
                        if dir == "" then
                            dir = getDefaultDownloadDir()
                        end
                        self.settings:saveSetting("download_dir", dir)
                        self.settings:flush()
                        UIManager:close(dialog)
                        UIManager:show(InfoMessage:new{
                            text = string.format(_("Download folder set to:\n%s"), dir),
                            timeout = 3,
                        })
                    end,
                },
            },
        },
    }
    UIManager:show(dialog)
    if type(dialog.onShowKeyboard) == "function" then
        dialog:onShowKeyboard()
    end
end

-- Direct In-Plugin Library Browser

function SpineSync:closeBrowserMenus()
    if type(self._browser_menus) ~= "table" then
        self._browser_menus = {}
        return
    end
    for i = #self._browser_menus, 1, -1 do
        local m = self._browser_menus[i]
        self._browser_menus[i] = nil
        if m then
            pcall(UIManager.close, UIManager, m)
        end
    end
end

function SpineSync:openBookInReader(filepath)
    if type(filepath) ~= "string" or filepath == "" then
        return false
    end
    self:closeBrowserMenus()
    local ReaderUI = loadOptionalModule("apps/reader/readerui")
    if not ReaderUI or type(ReaderUI.showReader) ~= "function" then
        UIManager:show(InfoMessage:new{
            text = _("Book downloaded, but ReaderUI is unavailable:\n") .. filepath,
            timeout = 4,
        })
        return false
    end
    local ok, err = pcall(ReaderUI.showReader, ReaderUI, filepath)
    if not ok then
        logger.warn("SpineSync: ReaderUI:showReader failed:", err)
        UIManager:show(InfoMessage:new{
            text = _("Could not open book: ") .. tostring(err),
            timeout = 4,
        })
        return false
    end
    return true
end

function SpineSync:showBrowserMenu(title, items)
    local Menu = loadOptionalModule("ui/widget/menu")
    if not Menu then
        UIManager:show(InfoMessage:new{
            text = _("KOReader Menu widget is unavailable."),
            timeout = 3,
        })
        return nil
    end

    self._browser_menus = self._browser_menus or {}
    local menu
    menu = Menu:new{
        title = title,
        item_table = items,
        is_borderless = true,
        is_popout = false,
        covers_fullscreen = true,
        close_callback = function()
            for i = #self._browser_menus, 1, -1 do
                if self._browser_menus[i] == menu then
                    table.remove(self._browser_menus, i)
                    break
                end
            end
            UIManager:close(menu)
        end,
    }
    table.insert(self._browser_menus, menu)
    UIManager:show(menu)
    return menu
end

function SpineSync:formatBookRowText(book)
    local title = trim(book.title or "")
    if title == "" then
        title = trim(book.file_name or book.id or _("Untitled"))
    end
    local series = trim(book.series_name or "")
    local series_part = ""
    if series ~= "" then
        local idx = tonumber(book.series_index)
        if idx then
            series_part = string.format(" (%s #%s)", series, tostring(book.series_index))
        else
            series_part = string.format(" (%s)", series)
        end
    end
    local authors = trim(book.authors_text or "")
    if authors ~= "" then
        return title .. series_part .. " — " .. authors
    end
    return title .. series_part
end

function SpineSync:formatBookRowMandatory(book, local_index)
    local on_device = self:findLocalBook(book, local_index) ~= nil
    local pct = tonumber(book.percentage)
    local pct_str = nil
    if pct and pct > 0 then
        pct_str = string.format("%d%%", math.floor(clampPercentage(pct) * 100 + 0.5))
    end
    if on_device and pct_str then
        return "[On device] " .. pct_str
    elseif on_device then
        return "[On device]"
    elseif pct_str then
        return pct_str
    end
    return ""
end

function SpineSync:handleBookTap(book, local_index)
    local existing = self:findLocalBook(book, local_index)
    if existing then
        self:openBookInReader(existing)
        return
    end
    if not self:isOnline() then
        UIManager:show(InfoMessage:new{
            text = _("Wi-Fi is off. Connect to Wi-Fi to download this book."),
            timeout = 3,
        })
        return
    end
    local dest_path, did_dl, dl_err = self:downloadBookToDevice(book, local_index)
    if dl_err or not dest_path then
        UIManager:show(InfoMessage:new{
            text = _("Download failed: ") .. tostring(dl_err or "unknown error"),
            timeout = 4,
        })
        return
    end
    local _unused_dl = did_dl
    self:openBookInReader(dest_path)
end

function SpineSync:handleBookHold(book, local_index, row_item, menu_holder)
    local existing = self:findLocalBook(book, local_index)
    local lines = { self:formatBookRowText(book) }
    local size_str = formatFileSize(book.size_bytes)
    if size_str ~= "" then
        table.insert(lines, _("Size: ") .. size_str)
    end
    if type(book.status) == "string" and book.status ~= "" then
        local status_line = _("Status: ") .. book.status
        local pct = tonumber(book.percentage)
        if pct and pct > 0 then
            status_line = status_line .. string.format(" (%d%%)", math.floor(clampPercentage(pct) * 100 + 0.5))
        end
        table.insert(lines, status_line)
    end
    if existing then
        table.insert(lines, _("Already on device: ") .. getBasename(existing))
    end

    if not ConfirmBox then
        UIManager:show(InfoMessage:new{
            text = table.concat(lines, "\n"),
            timeout = 4,
        })
        return
    end

    if existing then
        UIManager:show(ConfirmBox:new{
            text = table.concat(lines, "\n"),
            ok_text = _("Open"),
            cancel_text = _("Close"),
            ok_callback = function()
                self:openBookInReader(existing)
            end,
        })
        return
    end

    UIManager:show(ConfirmBox:new{
        text = table.concat(lines, "\n"),
        ok_text = _("Download & Open"),
        cancel_text = _("Download only"),
        ok_callback = function()
            self:handleBookTap(book, local_index)
        end,
        cancel_callback = function()
            if not self:isOnline() then
                UIManager:show(InfoMessage:new{
                    text = _("Wi-Fi is off. Connect to Wi-Fi to download this book."),
                    timeout = 3,
                })
                return
            end
            local dest_path, did_download, dl_err = self:downloadBookToDevice(book, local_index)
            if dl_err or not dest_path then
                UIManager:show(InfoMessage:new{
                    text = _("Download failed: ") .. tostring(dl_err or "unknown error"),
                    timeout = 4,
                })
                return
            end
            if row_item then
                row_item.mandatory = self:formatBookRowMandatory(book, local_index)
            end
            if menu_holder and menu_holder.menu and type(menu_holder.menu.updateItems) == "function" then
                pcall(menu_holder.menu.updateItems, menu_holder.menu)
            end
            UIManager:show(InfoMessage:new{
                text = did_download and _("Downloaded to device.") or _("Book is already on device."),
                timeout = 2,
            })
        end,
    })
end

function SpineSync:buildBookMenuItems(books, total, local_index, opts, menu_holder)
    opts = opts or {}
    local items = {}
    for idx, book in ipairs(books) do
        if type(book) == "table" then
            local row_item
            row_item = {
                text = self:formatBookRowText(book),
                mandatory = self:formatBookRowMandatory(book, local_index),
                callback = function()
                    self:handleBookTap(book, local_index)
                end,
                hold_callback = function()
                    self:handleBookHold(book, local_index, row_item, menu_holder)
                end,
            }
            table.insert(items, row_item)
        end
    end

    local offset = tonumber(opts.offset) or 0
    local page_count = tonumber(opts.page_count) or #books
    local limit = tonumber(opts.limit) or BROWSER_PAGE_LIMIT
    if opts.query_opts and type(total) == "number" and total > (offset + page_count) and page_count > 0 then
        local loaded = offset + page_count
        table.insert(items, {
            text = string.format(_("Load next page... (%d of %d)"), loaded, total),
            callback = function()
                local next_query = {
                    status = opts.query_opts.status,
                    sort = opts.query_opts.sort,
                    q = opts.query_opts.q,
                    limit = limit,
                    offset = offset + limit,
                }
                self:fetchAndShowBooks(opts.title or _("Spine Library"), next_query, menu_holder and menu_holder.menu, books)
            end,
        })
    end

    return items
end

function SpineSync:fetchAndShowBooks(title, query_opts, existing_menu, prev_books)
    query_opts = query_opts or {}
    if not self:isOnline() then
        UIManager:show(InfoMessage:new{
            text = _("Wi-Fi is off. Connect to Wi-Fi to browse your Spine library."),
            timeout = 3,
        })
        return nil
    end

    local limit = tonumber(query_opts.limit) or BROWSER_PAGE_LIMIT
    local offset = tonumber(query_opts.offset) or 0
    local params = {}
    if type(query_opts.q) == "string" and query_opts.q ~= "" then
        table.insert(params, "q=" .. urlEncode(query_opts.q))
    end
    if type(query_opts.status) == "string" and query_opts.status ~= "" then
        table.insert(params, "status=" .. urlEncode(query_opts.status))
    end
    if type(query_opts.sort) == "string" and query_opts.sort ~= "" then
        table.insert(params, "sort=" .. urlEncode(query_opts.sort))
    end
    table.insert(params, "limit=" .. tostring(limit))
    table.insert(params, "offset=" .. tostring(offset))

    local url = self:getServerURL() .. "/api/v1/koreader/books?" .. table.concat(params, "&")
    local status, resp, err = self:httpRequest("GET", url, nil, 15)
    if err then
        UIManager:show(InfoMessage:new{
            text = _("Failed to load books: ") .. tostring(err),
            timeout = 4,
        })
        return nil
    end
    if status == 401 or status == 403 then
        UIManager:show(InfoMessage:new{
            text = _("Authentication failed. Check your username and sync password."),
            timeout = 4,
        })
        return nil
    end
    if status ~= 200 or type(resp) ~= "table" then
        UIManager:show(InfoMessage:new{
            text = string.format(_("Failed to load books (HTTP %s)."), tostring(status)),
            timeout = 4,
        })
        return nil
    end

    local page_books = type(resp.books) == "table" and resp.books or {}
    local total = tonumber(resp.total) or #page_books

    local all_books = {}
    if type(prev_books) == "table" then
        for idx, b in ipairs(prev_books) do
            table.insert(all_books, b)
        end
    end
    local first_new_idx = #all_books + 1
    for idx, b in ipairs(page_books) do
        table.insert(all_books, b)
    end

    if #all_books == 0 then
        UIManager:show(InfoMessage:new{
            text = _("No books found."),
            timeout = 3,
        })
        return nil
    end

    local local_index = self:buildLocalBookIndex()
    local menu_holder = { menu = existing_menu }
    local items = self:buildBookMenuItems(all_books, total, local_index, {
        title = title,
        offset = offset,
        page_count = #page_books,
        limit = limit,
        query_opts = query_opts,
    }, menu_holder)

    if existing_menu and type(existing_menu.switchItemTable) == "function" then
        existing_menu:switchItemTable(title, items, first_new_idx)
        return existing_menu
    end

    local menu = self:showBrowserMenu(title, items)
    menu_holder.menu = menu
    return menu
end

function SpineSync:fetchAndShowShelfBooks(shelf)
    if type(shelf) ~= "table" then
        return nil
    end
    if not self:isOnline() then
        UIManager:show(InfoMessage:new{
            text = _("Wi-Fi is off. Connect to Wi-Fi to browse your Spine library."),
            timeout = 3,
        })
        return nil
    end

    local shelf_key = trim(shelf.id or shelf.slug or "")
    if shelf_key == "" then
        return nil
    end

    local url = self:getServerURL() .. "/api/v1/koreader/shelves/" .. urlEncode(shelf_key)
    local status, resp, err = self:httpRequest("GET", url, nil, 15)
    if err then
        UIManager:show(InfoMessage:new{
            text = _("Failed to load shelf: ") .. tostring(err),
            timeout = 4,
        })
        return nil
    end
    if status ~= 200 or type(resp) ~= "table" then
        UIManager:show(InfoMessage:new{
            text = string.format(_("Failed to load shelf (HTTP %s)."), tostring(status)),
            timeout = 4,
        })
        return nil
    end

    local books = type(resp.books) == "table" and resp.books or {}
    if #books == 0 then
        UIManager:show(InfoMessage:new{
            text = _("This shelf is empty."),
            timeout = 3,
        })
        return nil
    end

    local title = trim(shelf.name or (type(resp.shelf) == "table" and resp.shelf.name) or shelf_key)
    local local_index = self:buildLocalBookIndex()
    local menu_holder = { menu = nil }
    local items = self:buildBookMenuItems(books, #books, local_index, {
        title = title,
        offset = 0,
        page_count = #books,
    }, menu_holder)

    local menu = self:showBrowserMenu(title, items)
    menu_holder.menu = menu
    return menu
end

function SpineSync:fetchAndShowShelves()
    if not self:isOnline() then
        UIManager:show(InfoMessage:new{
            text = _("Wi-Fi is off. Connect to Wi-Fi to browse your Spine library."),
            timeout = 3,
        })
        return nil
    end

    local url = self:getServerURL() .. "/api/v1/koreader/shelves"
    local status, resp, err = self:httpRequest("GET", url, nil, 15)
    if err then
        UIManager:show(InfoMessage:new{
            text = _("Failed to load shelves: ") .. tostring(err),
            timeout = 4,
        })
        return nil
    end
    if status == 401 or status == 403 then
        UIManager:show(InfoMessage:new{
            text = _("Authentication failed. Check your username and sync password."),
            timeout = 4,
        })
        return nil
    end
    if status ~= 200 or type(resp) ~= "table" then
        UIManager:show(InfoMessage:new{
            text = string.format(_("Failed to load shelves (HTTP %s)."), tostring(status)),
            timeout = 4,
        })
        return nil
    end

    local shelves = type(resp.shelves) == "table" and resp.shelves or {}
    if #shelves == 0 then
        UIManager:show(InfoMessage:new{
            text = _("No shelves found in Spine."),
            timeout = 3,
        })
        return nil
    end

    local items = {}
    for idx, sh in ipairs(shelves) do
        if type(sh) == "table" then
            local name = trim(sh.name or sh.slug or sh.id or _("Untitled Shelf"))
            local label = (sh.is_shared == true) and (name .. " (shared)") or name
            local count = tonumber(sh.book_count) or 0
            table.insert(items, {
                text = label,
                mandatory = string.format(_("%d book(s)"), count),
                callback = function()
                    self:fetchAndShowShelfBooks(sh)
                end,
            })
        end
    end

    return self:showBrowserMenu(_("Spine Shelves"), items)
end

function SpineSync:showSearchDialog()
    local InputDialog = loadOptionalModule("ui/widget/inputdialog")
    if not InputDialog then
        UIManager:show(InfoMessage:new{
            text = _("Input dialog is unavailable."),
            timeout = 3,
        })
        return nil
    end
    local dialog
    dialog = InputDialog:new{
        title = _("Search Spine Library"),
        input = "",
        input_hint = _("Title, author, or series"),
        buttons = {
            {
                {
                    text = _("Cancel"),
                    id = "close",
                    callback = function()
                        UIManager:close(dialog)
                    end,
                },
                {
                    text = _("Search"),
                    is_enter_default = true,
                    callback = function()
                        local query = trim(dialog:getInputText() or "")
                        UIManager:close(dialog)
                        if query == "" then
                            return
                        end
                        self:fetchAndShowBooks(_("Search: ") .. query, {
                            q = query,
                            limit = BROWSER_PAGE_LIMIT,
                            offset = 0,
                        })
                    end,
                },
            },
        },
    }
    UIManager:show(dialog)
    if type(dialog.onShowKeyboard) == "function" then
        dialog:onShowKeyboard()
    end
    return dialog
end

function SpineSync:showLibraryBrowser()
    if not self:isConfigured() then
        UIManager:show(InfoMessage:new{
            text = _("Please configure Server URL, Username, and Sync Password first."),
            timeout = 4,
        })
        return nil
    end
    if not self:isOnline() then
        UIManager:show(InfoMessage:new{
            text = _("Wi-Fi is off. Connect to Wi-Fi to browse your Spine library."),
            timeout = 3,
        })
        return nil
    end

    local items = {
        {
            text = _("Currently Reading"),
            callback = function()
                self:fetchAndShowBooks(_("Currently Reading"), {
                    status = "reading",
                    limit = BROWSER_PAGE_LIMIT,
                    offset = 0,
                })
            end,
        },
        {
            text = _("My Shelves"),
            callback = function()
                self:fetchAndShowShelves()
            end,
        },
        {
            text = _("Recently Added"),
            callback = function()
                self:fetchAndShowBooks(_("Recently Added"), {
                    sort = "recent",
                    limit = BROWSER_PAGE_LIMIT,
                    offset = 0,
                })
            end,
        },
        {
            text = _("Search Spine..."),
            callback = function()
                self:showSearchDialog()
            end,
        },
        {
            text = _("Download all books to Kobo"),
            callback = function()
                self:syncShelfToDevice({
                    interactive = true,
                    slug = ALL_BOOKS_SHELF_SLUG,
                    label = _("All Books"),
                })
            end,
        },
    }

    return self:showBrowserMenu(_("Spine Library"), items)
end

function SpineSync:showDiagnostics()
    local local_index = self:buildLocalBookIndex()
    local local_count = 0
    for k in pairs(local_index.by_filename or {}) do
        if k then
            local_count = local_count + 1
        end
    end
    local lines = {
        "Spine Sync v" .. PLUGIN_VERSION,
        "Server: " .. (self:getServerURL() ~= "" and self:getServerURL() or "(not set)"),
        "User: " .. (self:getUsername() ~= "" and self:getUsername() or "(not set)"),
        "Online: " .. (self:isOnline() and "yes" or "no"),
        isAllBooksSyncTarget(self:getSyncShelfSlug())
            and "Sync target: All Books (entire library)"
            or ("Sync shelf: " .. self:getSyncShelfDisplayLabel() .. " (" .. self:getSyncShelfSlug() .. ")"),
        "Auto-sync shelf/library: " .. (self:isAutoSyncShelfEnabled() and "on" or "off"),
        "Download folder: " .. self:getDownloadDir(),
        "Downloaded EPUBs in folder: " .. tostring(local_count),
        "Periodic sync while reading: "
            .. self:getPeriodicSyncSummary(false)
            .. (self:isAutoSyncEnabled() and "" or " (paused: auto-sync off)"),
        "Wi-Fi on sleep: " .. (self:isEnableWifiOnSleepEnabled() and "on (opt-in)" or "off"),
    }
    UIManager:show(InfoMessage:new{
        text = table.concat(lines, "\n"),
        timeout = 8,
    })
end

-- Over-the-Air Plugin Self-Updater

function SpineSync:isPassiveUpdateCheckDue(now)
    now = now or os.time()
    local last_ts = tonumber(self.state and self.state:readSetting("last_update_check_ts")) or 0
    if last_ts <= 0 then
        return true
    end
    return (now - last_ts) >= UPDATE_CHECK_INTERVAL_SECONDS
end

function SpineSync:installPluginUpdate(manifest, opts)
    opts = opts or {}
    local interactive = opts.interactive ~= false

    local function fail(reason)
        logger.warn("SpineSync: plugin update aborted:", reason)
        if interactive then
            UIManager:show(InfoMessage:new{
                text = _("Spine plugin update failed: ") .. tostring(reason),
                timeout = 5,
            })
        end
        return false, reason
    end

    if self._update_in_progress then
        if interactive then
            UIManager:show(InfoMessage:new{
                text = _("Spine plugin update is already in progress."),
                timeout = 3,
            })
        end
        return false, "update already in progress"
    end

    if not self:isConfigured() then
        return fail(_("Spine account is not configured."))
    end

    if not self:isOnline() then
        if interactive then
            UIManager:show(InfoMessage:new{
                text = _("Wi-Fi is off. Connect to Wi-Fi to check for updates."),
                timeout = 4,
            })
        end
        return false, "offline"
    end

    if type(manifest) ~= "table" or type(manifest.files) ~= "table" or #manifest.files == 0 then
        return fail("invalid update manifest")
    end

    local target_version = type(manifest.version) == "string" and trim(manifest.version) or ""
    if target_version == "" then
        return fail("missing version in update manifest")
    end

    local has_main = false
    local has_meta = false
    local seen_names = {}
    for idx = 1, #manifest.files do
        local entry = manifest.files[idx]
        if type(entry) ~= "table" or type(entry.name) ~= "string" then
            return fail("invalid file entry in update manifest")
        end
        if not isAllowedPluginUpdateFilename(entry.name) then
            return fail("disallowed filename in update manifest: " .. tostring(entry.name))
        end
        if seen_names[entry.name] then
            return fail("duplicate filename in update manifest: " .. entry.name)
        end
        seen_names[entry.name] = true
        if entry.name == "main.lua" then
            has_main = true
        elseif entry.name == "_meta.lua" then
            has_meta = true
        end
    end

    if not has_main or not has_meta then
        return fail("update manifest is missing required plugin files")
    end

    local plugin_dir = self:getPluginDir()
    if type(plugin_dir) ~= "string" or trim(plugin_dir) == "" then
        return fail("unable to determine plugin directory")
    end

    self._update_in_progress = true
    local ret_ok, ret_val = false, nil

    local ok_run, run_err = pcall(function()
        local server_url = self:getServerURL()
        local staged = {}

        local function cleanupStaged()
            for idx = 1, #staged do
                pcall(os.remove, staged[idx].tmp_path)
            end
        end

        -- Phase 1: download every manifest file to a .update.tmp staging path.
        for idx = 1, #manifest.files do
            local entry = manifest.files[idx]
            local tmp_path = plugin_dir .. "/" .. entry.name .. ".update.tmp"
            local live_path = plugin_dir .. "/" .. entry.name
            local bak_path = plugin_dir .. "/" .. entry.name .. ".bak"
            local item = {
                name = entry.name,
                entry = entry,
                tmp_path = tmp_path,
                live_path = live_path,
                bak_path = bak_path,
                had_live = false,
                backed_up = false,
                swapped = false,
            }
            table.insert(staged, item)

            local dl_url = server_url .. "/api/v1/koreader/plugin/files/" .. urlEncode(entry.name)
            local dl_status, dl_err = self:httpDownloadFile(dl_url, tmp_path, 30)
            if dl_status ~= 200 or dl_err then
                cleanupStaged()
                ret_ok, ret_val = fail(
                    "download failed for " .. entry.name .. ": " .. tostring(dl_err or ("HTTP " .. tostring(dl_status)))
                )
                return
            end
        end

        -- Phase 2: verify every staged file before touching any live file.
        for idx = 1, #staged do
            local item = staged[idx]
            local actual_size = getFileStat(item.tmp_path)
            if not actual_size or actual_size <= 0 then
                cleanupStaged()
                ret_ok, ret_val = fail("staged file is empty: " .. item.name)
                return
            end

            local expected_size = tonumber(item.entry.size)
            if expected_size and expected_size > 0 and actual_size ~= expected_size then
                cleanupStaged()
                ret_ok, ret_val = fail(
                    string.format("size mismatch for %s (got %d, expected %d)", item.name, actual_size, expected_size)
                )
                return
            end

            local expected_sha = type(item.entry.sha256) == "string" and trim(item.entry.sha256):lower() or ""
            if #expected_sha == 64 and expected_sha:match("^[0-9a-f]+$") then
                local actual_sha = computeFileSHA256(item.tmp_path)
                if actual_sha ~= nil and actual_sha:lower() ~= expected_sha then
                    cleanupStaged()
                    ret_ok, ret_val = fail("checksum mismatch for " .. item.name)
                    return
                end
            end

            if item.name:lower():match("%.lua$") then
                local chunk, syntax_err = loadfile(item.tmp_path)
                if not chunk then
                    cleanupStaged()
                    ret_ok, ret_val = fail("syntax check failed for " .. item.name .. ": " .. tostring(syntax_err))
                    return
                end
                if item.name == "_meta.lua" then
                    local ok_meta, meta_tbl = pcall(chunk)
                    if not ok_meta or type(meta_tbl) ~= "table" or meta_tbl.name ~= "spine" then
                        cleanupStaged()
                        ret_ok, ret_val = fail("invalid _meta.lua metadata")
                        return
                    end
                end
            end
        end

        -- Phase 3: best-effort backup of existing live files.
        for idx = 1, #staged do
            local item = staged[idx]
            if getFileStat(item.live_path) ~= nil then
                item.had_live = true
                pcall(os.remove, item.bak_path)
                local ok_copy, copy_err = copyFile(item.live_path, item.bak_path)
                if ok_copy then
                    item.backed_up = true
                else
                    logger.warn("SpineSync: failed to back up", item.name, copy_err)
                end
            end
        end

        -- Phase 4: atomic swap with full rollback on any failure.
        local swap_err = nil
        for idx = 1, #staged do
            local item = staged[idx]
            local ok_ren, ren_err = os.rename(item.tmp_path, item.live_path)
            if not ok_ren then
                swap_err = "failed to replace " .. item.name .. ": " .. tostring(ren_err or "rename failed")
                break
            end
            item.swapped = true
        end

        if swap_err then
            for idx = 1, #staged do
                local item = staged[idx]
                if item.swapped then
                    if item.backed_up then
                        local ok_restore = os.rename(item.bak_path, item.live_path)
                        if not ok_restore then
                            copyFile(item.bak_path, item.live_path)
                            pcall(os.remove, item.bak_path)
                        end
                    elseif not item.had_live then
                        pcall(os.remove, item.live_path)
                    end
                elseif item.backed_up then
                    pcall(os.remove, item.bak_path)
                end
                pcall(os.remove, item.tmp_path)
            end
            ret_ok, ret_val = fail(swap_err)
            return
        end

        -- Phase 5: clean up backup files, persist state, and prompt to restart.
        for idx = 1, #staged do
            local item = staged[idx]
            if item.backed_up then
                pcall(os.remove, item.bak_path)
            end
            pcall(os.remove, item.tmp_path)
        end

        if self.state then
            self.state:saveSetting("last_notified_update_version", target_version)
            self.state:flush()
        end

        if interactive then
            if ConfirmBox then
                UIManager:show(ConfirmBox:new{
                    text = string.format(_("Updated Spine plugin to v%s.\nRestart KOReader now to apply?"), target_version),
                    ok_text = _("Restart now"),
                    cancel_text = _("Later"),
                    ok_callback = function()
                        if Event and type(Event.new) == "function"
                            and UIManager and type(UIManager.broadcastEvent) == "function" then
                            local ok_restart = pcall(function()
                                UIManager:broadcastEvent(Event:new("Restart"))
                            end)
                            if ok_restart then
                                return
                            end
                        end
                        UIManager:show(InfoMessage:new{
                            text = _("Please restart KOReader to finish updating."),
                            timeout = 5,
                        })
                    end,
                })
            else
                UIManager:show(InfoMessage:new{
                    text = _("Please restart KOReader to finish updating."),
                    timeout = 5,
                })
            end
        end

        ret_ok = true
        ret_val = {
            version = target_version,
            files_updated = #staged,
        }
    end)

    self._update_in_progress = false

    if not ok_run then
        return fail(tostring(run_err))
    end
    return ret_ok, ret_val
end

function SpineSync:checkForPluginUpdate(opts)
    opts = opts or {}
    local interactive = opts.interactive == true

    if not self:isConfigured() or not self:isOnline() then
        if interactive then
            local msg = not self:isOnline()
                and _("Wi-Fi is off. Connect to Wi-Fi to check for updates.")
                or _("Please configure Server URL, Username, and Sync Password first.")
            UIManager:show(InfoMessage:new{
                text = msg,
                timeout = 4,
            })
        end
        return false, not self:isOnline() and "offline" or "not_configured"
    end

    if not interactive and opts.respect_interval == true and not self:isPassiveUpdateCheckDue() then
        return true, { skipped = true, reason = "debounced" }
    end

    local url = self:getServerURL() .. "/api/v1/koreader/plugin/version"
    local status, resp, err = self:httpRequest("GET", url, nil, opts.timeout or 10)

    if err then
        if interactive then
            UIManager:show(InfoMessage:new{
                text = _("Update check failed: ") .. tostring(err),
                timeout = 4,
            })
        else
            logger.dbg("SpineSync: passive update check failed:", err)
        end
        return false, err
    end

    if status == 404 then
        if self.state then
            self.state:saveSetting("last_update_check_ts", os.time())
            self.state:flush()
        end
        if interactive then
            UIManager:show(InfoMessage:new{
                text = _("This Spine server does not support plugin updates yet."),
                timeout = 4,
            })
        end
        return false, "unsupported"
    end

    if status ~= 200 or type(resp) ~= "table" or type(resp.version) ~= "string" or trim(resp.version) == "" then
        if interactive then
            UIManager:show(InfoMessage:new{
                text = _("Update check failed (HTTP ") .. tostring(status) .. ").",
                timeout = 4,
            })
        end
        return false, "HTTP " .. tostring(status)
    end

    local remote_version = trim(resp.version)
    if self.state then
        self.state:saveSetting("last_update_check_ts", os.time())
        self.state:flush()
    end

    if compareVersions(PLUGIN_VERSION, remote_version) >= 0 then
        if interactive then
            UIManager:show(InfoMessage:new{
                text = string.format(_("Spine plugin is up to date (v%s)."), PLUGIN_VERSION),
                timeout = 4,
            })
        end
        return true, { update_available = false, version = remote_version }
    end

    if interactive then
        if ConfirmBox then
            UIManager:show(ConfirmBox:new{
                text = string.format(
                    _("Spine plugin update available: v%s → v%s.\nDownload and install now?"),
                    PLUGIN_VERSION,
                    remote_version
                ),
                ok_text = _("Update"),
                cancel_text = _("Cancel"),
                ok_callback = function()
                    self:installPluginUpdate(resp, { interactive = true })
                end,
            })
        else
            UIManager:show(InfoMessage:new{
                text = string.format(_("Spine plugin v%s available."), remote_version),
                timeout = 5,
            })
        end
        return true, { update_available = true, version = remote_version, manifest = resp }
    end

    local last_notified = self.state and self.state:readSetting("last_notified_update_version") or ""
    if last_notified ~= remote_version then
        if self.state then
            self.state:saveSetting("last_notified_update_version", remote_version)
            self.state:flush()
        end
        UIManager:show(InfoMessage:new{
            text = string.format(
                _("Spine plugin v%s available (Tools → Spine Sync → Check for plugin update)"),
                remote_version
            ),
            timeout = 5,
        })
        return true, { update_available = true, version = remote_version, notified = true }
    end

    return true, { update_available = true, version = remote_version, notified = false }
end

-- Reading Sessions Sync

local function extractSessionSortTimestamp(key, val)
    if type(key) == "string" then
        local started = tonumber(key:match("-(%d+)$"))
        if started then
            return started
        end
    end
    if type(val) == "number" then
        return val
    end
    return 0
end

local function shouldUploadSession(prev, s, recheck_cutoff)
    if prev == nil or prev == false then
        return true
    end
    if prev == true then
        return s.started_at >= recheck_cutoff
    end
    if type(prev) == "number" then
        if prev >= LEGACY_SENT_TIMESTAMP_MIN then
            return (s.ended_at > prev) or (s.started_at >= recheck_cutoff)
        end
        return s.seconds > prev
    end
    return true
end

function SpineSync:getSentSessionsMap()
    local sent = self.state:readSetting(self.state_prefix .. "sent_sessions")
    if type(sent) ~= "table" then
        return {}
    end
    return sent
end

function SpineSync:saveSentSessionsMap(sent)
    -- Prune oldest entries if map grows past limit while preserving stored values.
    local count = 0
    for unused in pairs(sent) do
        count = count + 1
    end
    if count > MAX_SENT_SESSION_ENTRIES then
        local entries = {}
        for k, v in pairs(sent) do
            table.insert(entries, {
                key = k,
                val = v,
                sort_ts = extractSessionSortTimestamp(k, v),
            })
        end
        table.sort(entries, function(a, b)
            if a.sort_ts ~= b.sort_ts then
                return a.sort_ts > b.sort_ts
            end
            return tostring(a.key) > tostring(b.key)
        end)
        local pruned = {}
        for i = 1, math.min(#entries, MAX_SENT_SESSION_ENTRIES) do
            pruned[entries[i].key] = entries[i].val
        end
        sent = pruned
    end
    self.state:saveSetting(self.state_prefix .. "sent_sessions", sent)
    self.state:flush()
end

local STAT_ROWS = 500
local STAT_BOOKS = 8
local EARLIEST_TIMER = 946684800 -- 2000-01-01 UTC

local function validHash(hash)
    return type(hash) == "string" and #hash == 32 and hash:match("^%x+$")
end

local function statsFloor(self, historical)
    return math.max(EARLIEST_TIMER, tonumber(self.state:readSetting("session_start")) or 0,
        historical and 0 or os.time() - SESSION_LOOKBACK_DAYS * 86400)
end

-- Never hold a read transaction over a network request or UI yield.
local function withStats(self, read)
    local path = DataStorage:getSettingsDir() .. "/statistics.sqlite3"
    local f, _, errno = io.open(path, "r")
    if not f then
        if errno ~= 2 then return {}, nil, "Cannot read statistics database" end
        -- ENOENT: statistics may never have been enabled.
        if self.state:readSetting("session_row_floor") == false then
            self.state:saveSetting("session_row_floor", 0)
        end
        return {}
    end
    f:close()
    local sq = openSQLite()
    if not sq then return {}, nil, "SQLite unavailable" end
    local ok, db = pcall(sq.open, path, "ro")
    if not ok or not db then return {}, nil, "Cannot open statistics database" end
    local stmt
    local function query(sql)
        stmt = assert(db:prepare(sql))
        local rows = {}
        while true do
            local row = stmt:step()
            if not row then break end
            rows[#rows+1] = row
        end
        stmt:close()
        stmt = nil
        return rows
    end
    local success, result, cursor = pcall(function()
        -- A failed account-switch snapshot must not open the entire log.
        -- Retry before the first successful read, including after a restart.
        if self.state:readSetting("session_row_floor") == false then
            local rows = query("SELECT coalesce(max(rowid), 0) FROM page_stat_data")
            self.state:saveSetting("session_row_floor", assert(tonumber(rows[1][1])))
        end
        return read(query)
    end)
    if stmt then pcall(stmt.close, stmt) end
    pcall(db.close, db)
    if not success then return {}, nil, "Statistics read failed: " .. tostring(result) end
    return result, cursor
end

-- A device clock can move backwards. Exclude already present rows even if
-- their timestamps would otherwise put them in the new account's window.
function SpineSync:markStatisticsBoundary()
    self.state:saveSetting("session_row_floor", false)
    local _, _, err = withStats(self, function() end)
    if err then logger.warn("SpineSync: statistics boundary pending:", err) end
end

-- Page through the smaller book table first. A LIMIT on an ordered join of
-- the entire page log would still sort the log on every sync.
local function statsBooks(query, floor, after)
    after = validHash(after) and after or ""
    return query(string.format([[
        SELECT DISTINCT lower(md5) AS hash FROM book b
        WHERE length(md5)=32 AND lower(md5) NOT GLOB '*[^0-9a-f]*' AND lower(md5) > '%s'
          AND EXISTS (SELECT 1 FROM page_stat_data WHERE id_book=b.id AND start_time >= %d)
        ORDER BY hash LIMIT %d]], after, floor, STAT_BOOKS+1))
end

local function bookPredicate(self, hash)
    assert(validHash(hash))
    return string.format("id_book IN (SELECT id FROM book WHERE lower(md5)='%s') AND rowid > %d",
        hash, self.state:readSetting("session_row_floor") or 0)
end

local function statsAllowed(self, hash)
    if self._blocked_stats[hash] then return false end
    if self:hasActiveDocument() and self:getDocumentHash() == hash then
        return self:ownsSidecar(self.ui.doc_settings, hash)
    end
    return true
end

local function checkpoint(device, s)
    local ok, digest = pcall(md5Hex, device .. "|" .. s.document)
    if not ok or not validHash(digest) then digest = s.document end
    s.session_id = string.format("ko-%s-%d", digest:sub(1, 12), s.started_at)
    s.utc_offset_minutes = getUtcOffsetMinutes(s.started_at)
    return s
end

function SpineSync:readUnsentSessions(device_id, opts)
    opts = opts or {}
    device_id = device_id or self:getDeviceID()
    local floor = statsFloor(self, opts.historical)
    local latest = os.time() + 86400
    local sent = self:getSentSessionsMap()
    local recheck = os.time() - LEGACY_SENT_SESSION_RECHECK_SECONDS
    local cursor = opts.cursor or {}
    local limit = (opts.max_batches or 5) * MAX_SESSIONS_PER_BATCH
    return withStats(self, function(query)
        local books = opts.hash and {{ opts.hash }} or statsBooks(query, floor, cursor.after)
        local unsent, budget = {}, STAT_ROWS
        for i, book in ipairs(books) do
            local hash = book[1]
            if i > STAT_BOOKS or budget == 0 or #unsent >= limit then return unsent, { after = books[i-1][1] } end
            if statsAllowed(self, hash) then
                local resume = cursor.hash == hash and cursor.time >= floor and cursor
                local cur = resume and resume.current or nil
                local where = bookPredicate(self, hash) .. string.format([[
                    AND typeof(start_time)='integer' AND typeof(duration)='integer'
                    AND duration BETWEEN 1 AND %d AND start_time+duration <= %d]], MAX_SESSION_SPAN, latest)
                local seek = resume and string.format(" AND (start_time,rowid) > (%d,%d)", cursor.time, cursor.id) or ""
                local rows = query(string.format([[
                    SELECT start_time,duration,rowid FROM page_stat_data WHERE %s AND start_time >= %d %s
                    ORDER BY start_time,rowid LIMIT %d]], where, floor, seek, budget+1))
                -- A timer just outside the window may be the start of the
                -- first group. Discard that entire connected tail, not just
                -- the first row. Do not export any out-of-window timestamps.
                local skip_until = resume and cursor.skip_until
                if not resume and rows[1] then
                    local prior = query(string.format([[
                        SELECT max(start_time+duration) FROM page_stat_data WHERE %s
                        AND start_time BETWEEN %d AND %d]], where,
                        floor-MAX_SESSION_SPAN-SESSION_GAP_SECONDS, floor-1))
                    skip_until = prior[1] and tonumber(prior[1][1])
                end
                local function finish()
                    if cur and cur.started_at >= floor and cur.seconds >= MIN_SESSION_SECONDS then
                        local item = checkpoint(device_id, cur)
                        if opts.historical or shouldUploadSession(sent[item.session_id], item, recheck) then
                            unsent[#unsent+1] = item
                        end
                    end
                    cur = nil
                end
                local function pause(prev)
                    return unsent, { after = i > 1 and books[i-1][1] or cursor.after, hash = hash,
                        time = tonumber(prev[1]), id = tonumber(prev[3]), current = cur, skip_until = skip_until }
                end
                for j, row in ipairs(rows) do
                    if budget == 0 or #unsent >= limit then return pause(rows[j-1]) end
                    budget = budget-1
                    local start = tonumber(row[1])
                    local last = start + tonumber(row[2])
                    if skip_until and start <= skip_until + SESSION_GAP_SECONDS then
                        skip_until = math.max(skip_until, last)
                    else
                        skip_until = nil
                        while start < last do
                            if cur and (start - cur.ended_at > SESSION_GAP_SECONDS or start >= cur.started_at + MAX_SESSION_SPAN) then
                                finish()
                            end
                            cur = cur or { document = hash, started_at = start, ended_at = start, seconds = 0 }
                            local stop = math.min(last, cur.started_at + MAX_SESSION_SPAN)
                            cur.seconds = cur.seconds + math.max(0, stop - math.max(start, cur.ended_at))
                            cur.ended_at = math.max(cur.ended_at, stop)
                            start = stop
                        end
                    end
                end
                if #unsent >= limit and cur then return pause(rows[#rows]) end
                finish()
            end
        end
        return unsent
    end)
end

-- Store short, account-local outcomes, never annotation text or HTTP bodies.
local function recordResult(self, hash, kind, outcome, failed)
    local key = self.state_prefix .. "book_results"
    local list = self.state:readSetting(key) or {}
    local entry = { hash = hash }
    for i, v in ipairs(list) do
        if v.hash == hash then entry = table.remove(list, i); break end
    end
    entry[kind] = (failed and "Error: " or "") .. tostring(outcome):sub(1, 160)
    entry.time = os.time()
    table.insert(list, 1, entry)
    list[101] = nil
    self.state:saveSetting(key, list)
    if failed then logger.warn("SpineSync:", kind, hash, outcome) end
end

function SpineSync:pushReadingSessions(opts)
    opts = opts or {}
    local device_id = self:getDeviceID()
    if not validDeviceID(device_id) then return false, "Missing or invalid device ID" end
    -- Scan position is NOT an acknowledgement. Rotate past rejected batches
    -- too; on wrap, only specifically accepted checkpoints are suppressed.
    local key = self.state_prefix .. "session_scan"
    if not opts.historical then opts.cursor = self.state:readSetting(key) end
    local unsent, cursor, read_err = self:readUnsentSessions(device_id, opts)
    if read_err then return false, read_err end
    if not opts.historical and (cursor or opts.cursor) then
        self.state:saveSetting(key, cursor or false)
        self.state:flush()
    end
    opts.cursor = cursor
    if #unsent == 0 then
        return true, 0
    end

    local sent = self:getSentSessionsMap()
    local url = self:getServerURL() .. "/api/v1/stats/sessions"
    local max_batches = opts.max_batches or 5
    local total_accepted = 0
    local batch_num, failure = 0, nil
    local rejected = opts.rejected or {}
    local idx = 1

    while idx <= #unsent and batch_num < max_batches do
        batch_num = batch_num + 1
        local batch = {}
        local seconds_by_sid = {}
        local last_idx = math.min(idx + MAX_SESSIONS_PER_BATCH - 1, #unsent)
        for i = idx, last_idx do
            table.insert(batch, unsent[i])
            seconds_by_sid[unsent[i].session_id] = unsent[i].seconds
        end
        idx = last_idx + 1

        local payload = {
            device_id = device_id,
            items = jsonArrayOrNil(batch),
        }

        local status, resp, err = self:httpRequest("PUT", url, payload, opts.timeout or 15)
        local accepted = not err and status == 200 and type(resp) == "table" and resp.accepted_session_ids
        if type(accepted) == "table" then
            for unused, sid in ipairs(accepted) do
                if seconds_by_sid[sid] then
                    sent[sid] = seconds_by_sid[sid]
                    seconds_by_sid[sid] = nil
                    total_accepted = total_accepted + 1
                end
            end
        end
        local documents = {}
        local reason = err or (status == 200 and "Missing session acknowledgement" or "HTTP " .. tostring(status))
        for _, item in ipairs(batch) do
            documents[item.document] = true
            if seconds_by_sid[item.session_id] then
                failure = reason
                rejected[item.document] = reason
            end
        end
        for hash in pairs(documents) do
            recordResult(self, hash, "sessions", rejected[hash] or "Accepted", rejected[hash])
        end
        self:saveSentSessionsMap(sent)
        if status == 401 or status == 403 then return false, reason, total_accepted, status end
        if opts.historical then coroutine.yield() end
    end

    if failure and (opts.historical or total_accepted == 0) then return false, failure, total_accepted end
    return true, total_accepted, failure
end

local function pageRows(self, query, hash, floor, first, before)
    local stop = before and string.format(" AND rowid < %d", before) or ""
    return query(string.format([[
        SELECT rowid,page,total_pages,start_time,duration FROM page_stat_data
        WHERE %s AND rowid >= %d %s AND start_time >= %d AND start_time+duration <= %d
          AND typeof(start_time)='integer' AND typeof(duration)='integer'
          AND typeof(page)='integer' AND typeof(total_pages)='integer'
          AND duration BETWEEN 1 AND 86400 AND page BETWEEN 0 AND total_pages
          AND total_pages <= 1000000
        ORDER BY rowid LIMIT %d]], bookPredicate(self, hash), first, stop, floor, os.time()+86400, STAT_ROWS+1))
end

local function pageTimer(row)
    local start = tonumber(row[4])
    return { page = tonumber(row[2]), total_pages = tonumber(row[3]),
        start_time = start, duration = tonumber(row[5]), utc_offset_minutes = getUtcOffsetMinutes(start) }
end

-- Page precision is independent of the grouped session ledger. Use rowid
-- rather than seconds as a high-water mark: ties and late inserts are common.
local function readPages(self, hash, cursor, historical)
    local floor = statsFloor(self, historical)
    return withStats(self, function(query)
        local rows = pageRows(self, query, hash, floor, cursor.id or 0)
        local pages, last = {}, cursor
        for _, row in ipairs(rows) do
            local id, start, duration = tonumber(row[1]), tonumber(row[4]), tonumber(row[5])
            -- Recheck the last timer for in-place growth.
            if id ~= cursor.id or duration > (cursor.duration or 0) or start ~= cursor.start then
                pages[#pages+1] = pageTimer(row)
                last = { id = id, start = start, duration = duration }
                if #pages == STAT_ROWS then break end
            end
        end
        return pages, last
    end)
end

local function bookSummary(self, ds, historical)
    local key, summary = summaryKey(ds)
    if not key then return end
    local date = summary.modified
    local year, month, day
    if type(date) == "string" then year, month, day = date:match("^(%d%d%d%d)%-(%d%d)%-(%d%d)$") end
    if year and tonumber(year) >= 2000 then
        local ok, ts = pcall(os.time, { year = tonumber(year), month = tonumber(month), day = tonumber(day), hour = 12 })
        if ok and ts and os.date("%Y-%m-%d", ts) == date and date <= os.date("%Y-%m-%d", os.time()) then
            -- A date alone cannot prove ownership on the day of a switch.
            local boundary = tonumber(self.state:readSetting("session_start"))
            if boundary and date <= os.date("%Y-%m-%d", boundary - 1) then return nil, nil, key end
            if not historical and date < os.date("%Y-%m-%d", statsFloor(self, false)) then return nil, nil, key end
            return { status = summary.status, modified = date, utc_offset_minutes = getUtcOffsetMinutes(ts) }, nil, key
        end
    end
    return nil, "Invalid " .. summaryLabels[key] .. " date", key
end

local function postPages(self, hash, pages, summary, timeout)
    local device = self:getDeviceID()
    if not validDeviceID(device) then return false, "Invalid device ID" end
    local status, resp, err = self:httpRequest("POST", self:getServerURL() .. "/api/v1/stats/koreader/pages", {
        device_id = device, document = hash, pages = asJSONArray(pages), summary = summary,
    }, timeout)
    if err or status ~= 200 then return false, err or "HTTP " .. tostring(status), status end
    local key = summary and summaryKeys[summary.status] or "finished"
    -- Older servers can acknowledge timers with a finished flag but cannot
    -- acknowledge a hold. Advance the page cursor and retry only the mark.
    if type(resp) ~= "table" or resp.document ~= hash or resp.accepted ~= #pages
        or (type(resp.finished) ~= "boolean" and type(resp[key]) ~= "boolean") then
        return false, "Invalid page receipt"
    end
    return true, resp[key] == true
end

local function pageState(self)
    local key = self.state_prefix .. "page_sync"
    local state = self.state:readSetting(key)
    local device = self:getDeviceID()
    local floor = self.state:readSetting("session_start")
    if not state or state.device ~= device or state.floor ~= floor then
        state = { device = device, floor = floor, books = {} }
        self.state:saveSetting(key, state)
    end
    state.pending = state.pending or {}
    -- Group receipts by UTC day so expiry costs at most one window of
    -- buckets, not a walk over every timer. SQL enforces the exact cutoff.
    state.durations = state.durations or {}
    local first = math.floor(statsFloor(self) / 86400)
    for day in pairs(state.durations) do
        if day < first then state.durations[day] = nil end
    end
    return state
end

-- Match the server's (document, device, start, page, total_pages) identity
-- and max-duration upsert. Never infer a receipt from a local scan.
local function timerKey(start, page, total)
    return math.floor(start / 86400), string.format("%d:%d:%d", start % 86400, page, total)
end

local function rememberTimers(self, hash, pages)
    local days, floor = pageState(self).durations, statsFloor(self)
    for _, p in ipairs(pages) do
        if p.start_time >= floor then
            local day, key = timerKey(p.start_time, p.page, p.total_pages)
            days[day] = days[day] or {}
            local times = days[day][hash] or {}
            days[day][hash] = times
            times[key] = math.max(times[key] or 0, p.duration)
        end
    end
end

-- KOReader merges may extend any row without changing its rowid. Revisit
-- one slice below the forward cursor. Pre-upgrade rows without a duration
-- receipt are uploaded once rather than assuming their current value stuck.
local function readOlderTimers(self, state, hash, capacity)
    local ack = state.books[hash]
    return withStats(self, function(query)
        local rows = pageRows(self, query, hash, statsFloor(self), (ack.recheck or 0)+1, ack.cursor.id)
        local pages = {}
        for i, row in ipairs(rows) do
            if i > STAT_ROWS or #pages == capacity then return pages, tonumber(rows[i-1][1]) end
            local day, key = timerKey(tonumber(row[4]), tonumber(row[2]), tonumber(row[3]))
            local times = state.durations[day] and state.durations[day][hash]
            if not times or tonumber(row[5]) > (times[key] or 0) then
                pages[#pages+1] = pageTimer(row)
            end
        end
        return pages -- wrap on the next pass
    end)
end

local function summaryAcknowledged(ack, summary)
    return ack and ack[summaryKeys[summary.status]] == summary.modified
end

-- Save a locator, not a snapshot: the book or mark can change before the
-- next connection. One entry per document.
local function rememberSummary(self, hash)
    if not hash then return end
    local state = pageState(self)
    local summary = bookSummary(self, self.ui.doc_settings)
    local path
    if summary and not summaryAcknowledged(state.books[hash], summary) and statsAllowed(self, hash) then
        path = self.ui.document.file
    end
    if state.pending[hash] ~= path then
        state.pending[hash] = path
        self.state:flush()
    end
end

local function closedBookSettings(self, hash, path)
    -- Do not trust a cached size/mtime or an old sidecar checksum after a
    -- same-name replacement. Never reopen the reader's live settings.
    if self:hasActiveDocument() and self.ui.document.file == path then return end
    if self:getFilePartialMD5(path, nil, {}) ~= hash then return end
    local ds = assert(DocSettings:open(path), "Cannot open book settings")
    local saved = ds:readSetting("partial_md5_checksum")
    if (saved and (not validHash(saved) or saved:lower() ~= hash)) or not self:ownsSidecar(ds, hash) then
        self._blocked_stats[hash] = true
        return
    end
    return ds
end

local function closedSummary(self, hash, path)
    local ds = closedBookSettings(self, hash, path)
    if ds then return bookSummary(self, ds) end
end

-- One closed book per automatic pass. Rotate even on errors; a missing
-- sidecar or a failed PUT must not starve other books on the next wake.
local function retryClosedProgress(self, active)
    local entries = self.state:readSetting(self.state_prefix .. "progress_state")
    if type(entries) ~= "table" then return end
    local cursor = self.state_prefix .. "progress_after"
    local after = self.state:readSetting(cursor) or ""
    local auto_apply = self:isAutoApplyProgressEnabled()
    local first, following
    for hash, entry in pairs(entries) do
        if validHash(hash) and hash ~= active and type(entry) == "table" and entry.dirty
            and type(entry.path) == "string" and type(entry.pending) == "table"
            and (auto_apply or not entry.pending.winner) then
            if not first or hash < first then first = hash end
            if hash > after and (not following or hash < following) then following = hash end
        end
    end
    local hash = following or first
    if not hash then return end
    self.state:saveSetting(cursor, hash)
    self.state:flush()
    local entry = entries[hash]
    local turn, ts = entry.pending, tonumber(entry.last_page_turn_ts)
    if not ts or ts <= 0 or type(turn.progress) ~= "string" or turn.progress == ""
        or type(turn.percentage) ~= "number" then return end
    local ds = closedBookSettings(self, hash, entry.path)
    if not ds or not ds:readSetting("spine_sync") or summaryKey(ds) then return end
    if turn.winner then return self:applyClosedProgress(ds, hash, turn.winner) end
    local resp, err = putProgress(self, hash, turn, ts, 3, true)
    if not resp then
        logger.warn("SpineSync: closed progress retry failed:", err)
        return
    end
    local local_progress = ds:readSetting("last_xpointer") or tostring(ds:readSetting("last_page") or "")
    if local_progress ~= "" and local_progress == resp.progress
        and not positionsDiffer(local_progress, ds:readSetting("percent_finished"), resp.progress, resp.percentage) then
        self:saveProgressState(hash, resp.timestamp, resp.progress, resp.percentage)
        return
    end
    -- Manual confirmation (or a non-XPointer) needs a live reader.
    turn.winner = resp
    self.state:flush()
    if auto_apply then self:applyClosedProgress(ds, hash, resp) end
end

local function sendPrecision(self, hash, pages, summary, timeout)
    local ok, result, status = postPages(self, hash, pages, summary, timeout)
    if #pages > 0 then
        if ok then rememberTimers(self, hash, pages) end
        recordResult(self, hash, "pages", ok and (#pages .. " accepted") or result, not ok)
    end
    if summary then
        local key = summaryKeys[summary.status]
        if ok and result then
            local state = pageState(self)
            local ack = state.books[hash] or {}
            -- Only the latest mark applies, even for same-day switches.
            ack.finished, ack.on_hold = nil, nil
            ack[key] = summary.modified
            state.books[hash] = ack
            state.pending[hash] = nil
            recordResult(self, hash, summaryLabels[key], summary.modified)
        else
            recordResult(self, hash, summaryLabels[key], ok and "Not applied (stale or unknown book)" or result, true)
        end
    end
    return ok, result, status
end

-- Fresh rows have first claim on the batch. Never mix repairs with a
-- summary. After a rejected repair, send the next fresh batch alone.
local function sendRecent(self, state, hash, pages, cursor, summary, timeout)
    local ack = state.books[hash]
    local fresh, scanned, last = #pages, false, nil
    if ack.cursor and not summary and fresh < STAT_ROWS and (fresh == 0 or not ack.retry_fresh) then
        local older, next_id, err = readOlderTimers(self, state, hash, STAT_ROWS-fresh)
        if err then
            if fresh == 0 then
                recordResult(self, hash, "pages", err, true)
                return false, err
            end
        else
            for _, page in ipairs(older) do pages[#pages+1] = page end
            scanned, last = true, next_id
        end
    end
    if #pages > 0 or summary then
        local ok, result = sendPrecision(self, hash, pages, summary, timeout)
        if not ok then
            if #pages > fresh then ack.retry_fresh = true end
            return false, result
        end
        if fresh > 0 then ack.cursor = cursor end
        if #pages > 0 then ack.retry_fresh = nil end
        if summary and not result then
            return false, summaryLabels[summaryKeys[summary.status]] .. " not applied (stale or unknown book)"
        end
    end
    if scanned then ack.recheck = last end
    return true, #pages
end

-- At most one extra request. Connect/resume rotate even after a failure;
-- close and current-book sync spend their budget on the open book.
function SpineSync:pushRecentPages(active_only, timeout)
    local state = pageState(self)
    local active = self:getDocumentHash()
    local books, _, err
    if active_only then
        books = active and {{ active }} or {}
    else
        books, _, err = withStats(self, function(query) return statsBooks(query, statsFloor(self), state.after) end)
        -- Share the statistics scan cursor with summary-only books. A stale
        -- receipt or failed chunk must not monopolize the next connection.
        local seen = {}
        for _, book in ipairs(books) do seen[book[1]] = true end
        local function include(hash)
            if not seen[hash] and (not state.after or hash > state.after) then
                books[#books+1] = { hash }
                seen[hash] = true
            end
        end
        for hash in pairs(state.pending) do include(hash) end
        if active and summaryKey(self.ui.doc_settings) then include(active) end
        table.sort(books, function(a, b) return a[1] < b[1] end)
    end
    local recheck
    for i, book in ipairs(books) do
        if i > STAT_BOOKS then break end
        local hash = book[1]
        if not active_only then state.after = books[i+1] and hash or nil end
        local ack = state.books[hash] or {}
        local checked, summary, date_err, key = true
        if hash == active then
            summary, date_err, key = bookSummary(self, self.ui.doc_settings)
        elseif state.pending[hash] then
            checked, summary, date_err, key = pcall(closedSummary, self, hash, state.pending[hash])
        end
        if not checked then
            -- A temporary read error is not evidence the mark was removed.
            logger.warn("SpineSync: cannot check book summary:", summary)
        elseif not statsAllowed(self, hash) then
            state.pending[hash] = nil
        else
            if summary and summaryAcknowledged(ack, summary) then summary = nil end
            if not summary then state.pending[hash] = nil end
            local pages, cursor, read_err = readPages(self, hash, ack.cursor or {})
            -- The server checks for later reading before applying a mark.
            -- A full chunk may still have a newer timer waiting behind it.
            if read_err or #pages == STAT_ROWS then summary = nil end
            if date_err then recordResult(self, hash, summaryLabels[key], date_err, true) end
            if read_err then recordResult(self, hash, "pages", read_err, true) end
            if #pages > 0 or summary then
                state.books[hash] = ack
                local ok, result = sendRecent(self, state, hash, pages, cursor, summary, timeout)
                self.state:flush()
                if not ok then return false, result end
                return not date_err, date_err or result
            end
            err = err or read_err or date_err
            if not recheck and ack.cursor and not read_err then recheck = i end
        end
    end
    -- Only use an otherwise idle request slot, after checking new timers
    -- and summaries across the whole book slice. Rotate even on failure.
    if recheck then
        local hash = books[recheck][1]
        if not active_only then state.after = books[recheck+1] and hash or nil end
        local ok, result = sendRecent(self, state, hash, {}, nil, nil, timeout)
        self.state:flush()
        if not ok then return false, result end
        return not err, err or result
    end
    if not active_only and #books == 0 then state.after = nil end
    self.state:flush()
    return not err, err or 0
end

-- Manual Actions

local function backfillError(job, err, status)
    job.errors = job.errors + 1
    job.last_error = tostring(err)
    if status == 401 or status == 403 then
        job.stopped = true
        job.last_error = string.format(_("Upload stopped (HTTP %d). Check your Spine username, sync password and permissions, then retry."), status)
    end
end

-- Read one sidecar at a time, including finished and held books outside the sweep.
-- Never reopen the live sidecar behind ReaderAnnotation's back.
local function visitSidecar(self, job, path, active)
    local ds = active and self.ui.doc_settings or DocSettings:open(path)
    local hash = active and self:getDocumentHash() or self:getFilePartialMD5(path, ds, {})
    if not hash or not ds then
        job.skipped = job.skipped + 1
        return
    end
    if job.hash and hash ~= job.hash then return end
    if not self:ownsSidecar(ds, hash) then
        self._blocked_stats[hash] = true
        job.skipped = job.skipped + 1
        return
    end
    if job.kind == "annotations" then
        local opts = { upload_only = true, timeout = 10 }
        local ok, result, status
        if active then
            ok, result, status = self:syncCurrentDocument(opts)
        else
            ok, result, status = self:syncClosedBookAnnotations(path, hash, ds, opts)
        end
        if not ok then
            recordResult(self, hash, "annotations", result, true)
            backfillError(job, result, status)
        elseif not result.skipped then
            job.highlights = job.highlights + result.uploaded_annotations
            job.bookmarks = job.bookmarks + result.uploaded_bookmarks
            recordResult(self, hash, "annotations", string.format("%d highlights, %d bookmarks",
                result.uploaded_annotations, result.uploaded_bookmarks))
        end
    else
        local summary, err, key = bookSummary(self, ds, true)
        if summary then
            -- Check ownership before scanning timers, but do not apply a
            -- mark until the server has seen subsequent reading.
            job.summaries[#job.summaries+1] = { hash = hash, summary = summary }
        elseif err then
            recordResult(self, hash, summaryLabels[key], err, true)
            backfillError(job, err)
        elseif key then
            job.skipped = job.skipped + 1
        end
    end
end

local function backfillSidecars(self, job)
    local seen = {}
    local function visit(path, active)
        if type(path) ~= "string" or seen[path] then return end
        seen[path] = true
        if not active and not getFileStat(path) then return end
        local ok, err = pcall(visitSidecar, self, job, path, active)
        if not ok then backfillError(job, err) end
        coroutine.yield()
    end
    if self:hasActiveDocument() then visit(self.ui.document.file, true) end
    local history = loadOptionalModule("readhistory")
    for _, entry in ipairs(history and history.hist or {}) do
        if type(entry) == "table" then visit(entry.file) end
    end
    local dir = self:getDownloadDir()
    if lfs and lfs.dir and lfs.attributes(dir, "mode") == "directory" then
        for entry in lfs.dir(dir) do
            if entry:lower():match("%.epub$") then visit(dir .. "/" .. entry) end
        end
    end
end

local function backfillStats(self, job)
    local opts = { historical = true, hash = job.hash, timeout = 10, rejected = {} }
    repeat
        local ok, count, partial, status = self:pushReadingSessions(opts)
        if not ok then
            backfillError(job, count, status)
            if partial == nil then return end -- unknown history; do not send summaries
        end
        job.sessions = job.sessions + (ok and count or partial)
        coroutine.yield()
    until not opts.cursor

    local after
    repeat
        local books, _, err = withStats(self, function(query) return statsBooks(query, statsFloor(self, true), after) end)
        if err then backfillError(job, err); return end
        if job.hash then books = {{ job.hash }} end
        for i, book in ipairs(books) do
            if i > STAT_BOOKS then break end
            local hash = book[1]
            after = hash
            if statsAllowed(self, hash) then
                -- This scan position is local to the confirmed run. A failed
                -- chunk must not prevent later chunks or books being sent.
                local cursor, failed = {}, nil
                repeat
                    local pages, last, read_err = readPages(self, hash, cursor, true)
                    if read_err then
                        failed = read_err
                        backfillError(job, read_err)
                    elseif #pages > 0 then
                        local ok, result, status = sendPrecision(self, hash, pages, nil, 10)
                        if ok then
                            job.pages = job.pages + #pages
                            if not failed then
                                local ack = pageState(self).books
                                ack[hash] = ack[hash] or {}
                                if last.id > (ack[hash].cursor or { id = 0 }).id then ack[hash].cursor = last end
                            end
                        else
                            failed = result
                            backfillError(job, result, status)
                        end
                        cursor = last
                    end
                    coroutine.yield()
                until #pages < STAT_ROWS
                if failed then
                    opts.rejected[hash] = failed
                    recordResult(self, hash, "pages", failed, true)
                end
            end
        end
    until #books <= STAT_BOOKS

    for _, entry in ipairs(job.summaries) do
        local hash = entry.hash
        if opts.rejected[hash] or not statsAllowed(self, hash) then
            job.skipped = job.skipped + 1
        else
            local ok, applied, status = sendPrecision(self, hash, {}, entry.summary, 10)
            local key = summaryKeys[entry.summary.status]
            if ok and applied then job[key] = job[key] + 1
            else backfillError(job, ok and summaryLabels[key] .. " not applied" or applied, status) end
            coroutine.yield()
        end
    end
end

function SpineSync:confirmBackfill(kind, hash)
    if not ConfirmBox or not self:isConfigured() or self._sync_in_progress then
        UIManager:show(InfoMessage:new{ text = _("Cannot start upload. Check configuration and wait for sync to finish.") })
        return
    end
    local token = self._account_token
    local function start()
        if self._account_token ~= token or self._sync_in_progress or not self:isConfigured() then return end
        local job = { hash = hash, kind = kind, summaries = {}, sessions = 0, pages = 0, finished = 0, on_hold = 0,
            highlights = 0, bookmarks = 0, skipped = 0, errors = 0 }
        local worker = coroutine.create(function()
            backfillSidecars(self, job)
            if kind == "history" then backfillStats(self, job) end
        end)
        -- Yield between network calls and SQLite slices. Nothing schedules a
        -- historical upload again after cancellation, restart or account change.
        local function step()
            if self._backfill_step ~= step or self._account_token ~= token then return end
            local ok, err
            if self:isOnline() then ok, err = coroutine.resume(worker) else err = "Offline" end
            -- Every request yields after accounting for its receipts. Never
            -- resume any phase of the job after an authentication failure.
            if ok and not job.stopped and coroutine.status(worker) ~= "dead" then
                UIManager:scheduleIn(0.05, step)
                return
            end
            self._backfill_step, self._sync_in_progress = nil, false
            if not ok then backfillError(job, err) end
            self.state:flush()
            local text = kind == "history" and string.format(_("Accepted: %d sessions, %d pages, %d Finished, %d On hold."),
                job.sessions, job.pages, job.finished, job.on_hold)
                or string.format(_("Uploaded: %d highlights, %d bookmarks."), job.highlights, job.bookmarks)
            text = text .. string.format(_("\nSkipped books: %d. Errors: %d."), job.skipped, job.errors)
            if job.last_error then text = text .. "\n" .. job.last_error .. _("\nSee Book diagnostics and retry.") end
            UIManager:show(InfoMessage:new{ text = text })
        end
        self._sync_in_progress, self._backfill_step = true, step
        UIManager:scheduleIn(0.05, step)
    end
    local what = kind == "history" and _("all eligible reading sessions, page times, Finished and On hold dates, including old books")
        or _("saved highlights, notes and bookmarks, including finished and held books (upload only, no deletions)")
    UIManager:show(ConfirmBox:new{
        text = string.format(_("Upload %s to %s at %s?\n%s\nKeep KOReader awake until the report appears."),
            what, self:getUsername(), self:getServerURL(), hash or _("All eligible books on this device")),
        ok_text = _("Upload"),
        ok_callback = function() if token == self._account_token then self:runWithNetwork(start) end end,
    })
end

function SpineSync:showBookDiagnostics()
    local items, active = {}, self:getDocumentHash()
    local token = self._account_token
    local function add(entry)
        local hash = entry.hash
        local lines = { hash }
        if hash == active then
            lines[#lines+1] = getBasename(self.ui.document.file)
            local mark = summaryKey(self.ui.doc_settings)
            if not self:ownsSidecar(self.ui.doc_settings, hash) then
                lines[#lines+1] = _("Skipped: different or unknown owner")
            elseif mark == "finished" then
                lines[#lines+1] = _("Finished locally; position sync blocked")
            elseif mark == "on_hold" then
                lines[#lines+1] = _("On hold locally; position sync blocked")
            elseif self._dirty_progress_by_doc[hash] or self:getProgressState(hash).dirty then
                lines[#lines+1] = _("Position pending")
            end
        end
        if entry.time then lines[#lines+1] = os.date("%Y-%m-%d %H:%M", entry.time) end
        local failed = false
        for _, k in ipairs({ "sessions", "pages", "Finished", "On hold", "annotations" }) do
            if entry[k] then
                lines[#lines+1] = k .. ": " .. entry[k]
                if entry[k]:match("^Error:") then failed = true end
            end
        end
        local label = (active == hash and _("Current: ") or "") .. hash:sub(1, 12)
        if failed then label = label .. _(" — error") end
        local function retry(kind)
            if token == self._account_token then self:confirmBackfill(kind, hash) end
        end
        items[#items+1] = { text = label, callback = function()
            if token ~= self._account_token then return end
            self:showBrowserMenu(label, {
                { text = _("View details"), callback = function()
                    UIManager:show(InfoMessage:new{ text = table.concat(lines, "\n") })
                end },
                { text = _("Retry reading history"), callback = function() retry("history") end },
                { text = _("Retry saved annotations"), callback = function() retry("annotations") end },
            })
        end }
    end
    local results = self.state:readSetting(self.state_prefix .. "book_results") or {}
    local current
    for _, entry in ipairs(results) do if entry.hash == active then current = entry end end
    if active then add(current or { hash = active }) end
    for _, entry in ipairs(results) do if entry.hash ~= active then add(entry) end end
    if #items == 0 then UIManager:show(InfoMessage:new{ text = _("No book sync results yet.") }); return end
    self:showBrowserMenu(_("Book diagnostics and retry"), items)
end

function SpineSync:manualSync()
    if not self:isConfigured() then
        UIManager:show(InfoMessage:new{
            text = _("Please configure Server URL, Username, and Sync Password first."),
            timeout = 4,
        })
        return
    end
    if self._sync_in_progress then
        UIManager:show(InfoMessage:new{
            text = _("Spine sync is already in progress."),
            timeout = 2,
        })
        return
    end

    self:runWithNetwork(function()
        self._sync_in_progress = true
        local ok_all, run_err = pcall(function()
            local lines = {}
            local had_error = false

            if self:hasActiveDocument() then
                local ok_pull, pull_res = self:pullCurrentProgress({ timeout = 15, quiet = true })
                if not ok_pull and pull_res ~= "no_document" then
                    had_error = true
                    table.insert(lines, _("Progress pull failed: ") .. tostring(pull_res))
                elseif type(pull_res) == "table" and pull_res.updated then
                    table.insert(lines, string.format(
                        _("Progress synced to %d%% from %s."),
                        math.floor((pull_res.percentage or 0) * 100 + 0.5),
                        tostring(pull_res.device or _("another device"))
                    ))
                elseif type(pull_res) == "table" and pull_res.reason == "finished" then
                    table.insert(lines, _("Marked Finished; position left unchanged."))
                elseif type(pull_res) == "table" and pull_res.reason == "on_hold" then
                    table.insert(lines, _("On hold; position left unchanged."))
                elseif type(pull_res) == "table" and pull_res.prompted then
                    table.insert(lines, _("Remote progress available (confirm to jump)."))
                else
                    local ok_push, push_res = self:pushCurrentProgress({ timeout = 15 })
                    if not ok_push and push_res ~= "no_document" and push_res ~= "no_progress" then
                        had_error = true
                        table.insert(lines, _("Progress push failed: ") .. tostring(push_res))
                    elseif ok_push and type(push_res) == "table" then
                        if push_res.skipped then
                            table.insert(lines, string.format(
                                _("Progress already up to date (%d%%)."),
                                math.floor((push_res.percentage or 0) * 100 + 0.5)
                            ))
                        else
                            table.insert(lines, string.format(
                                _("Progress pushed (%d%%)."),
                                math.floor((push_res.percentage or 0) * 100 + 0.5)
                            ))
                        end
                    end
                end

                local ok_doc, doc_res = self:syncCurrentDocument({ timeout = 15, closing = false })
                if not ok_doc then
                    had_error = true
                    table.insert(lines, _("Highlights sync failed: ") .. tostring(doc_res))
                elseif type(doc_res) == "table" and doc_res.matched == false then
                    table.insert(lines, _("Book not matched in Spine library yet."))
                elseif type(doc_res) == "table" then
                    local pulled = (doc_res.annotations_upserted or 0) + (doc_res.bookmarks_upserted or 0)
                    local removed = (doc_res.annotations_deleted or 0) + (doc_res.bookmarks_deleted or 0)
                    table.insert(lines, string.format(
                        _("Synced %d highlight(s), %d bookmark(s) (pulled %d, removed %d)."),
                        doc_res.uploaded_annotations or 0,
                        doc_res.uploaded_bookmarks or 0,
                        pulled,
                        removed
                    ))
                end
            else
                table.insert(lines, _("No active book open."))
            end

            local ok_pages, pages = self:pushRecentPages(true, 10)
            if not ok_pages then
                had_error = true
                table.insert(lines, _("Page / book status sync failed: ") .. tostring(pages))
            elseif pages > 0 then
                table.insert(lines, string.format(_("Uploaded %d page timer(s)."), pages))
            end
            local ok_sess, sess_res, partial = self:pushReadingSessions({ timeout = 15, max_batches = 10 })
            if ok_sess and partial then
                had_error = true
                table.insert(lines, _("Some sessions were not accepted: ") .. tostring(partial))
            elseif not ok_sess then
                had_error = true
                table.insert(lines, _("Reading sessions sync failed: ") .. tostring(sess_res))
            elseif (tonumber(sess_res) or 0) > 0 then
                table.insert(lines, string.format(_("Uploaded %d reading session(s)."), sess_res))
            end

            UIManager:show(InfoMessage:new{
                text = table.concat(lines, "\n"),
                timeout = had_error and 5 or 3,
            })
        end)
        self._sync_in_progress = false

        if not ok_all then
            logger.warn("SpineSync: manual sync error:", run_err)
            UIManager:show(InfoMessage:new{
                text = _("Spine sync error: ") .. tostring(run_err),
                timeout = 4,
            })
        end
    end)
end

function SpineSync:manualSyncInProgressBooks()
    if not self:isConfigured() then
        UIManager:show(InfoMessage:new{
            text = _("Please configure Server URL, Username, and Sync Password first."),
            timeout = 4,
        })
        return
    end
    if self._sync_in_progress then
        UIManager:show(InfoMessage:new{
            text = _("Spine sync is already in progress."),
            timeout = 2,
        })
        return
    end

    self:runWithNetwork(function()
        self._sync_in_progress = true
        local ok_all, run_err = pcall(function()
            local ok_sweep, res = self:syncInProgressBooks({ timeout = 15 })
            if not ok_sweep then
                UIManager:show(InfoMessage:new{
                    text = _("In-progress books sync failed: ") .. tostring(res),
                    timeout = 4,
                })
                return
            end
            UIManager:show(InfoMessage:new{
                text = string.format(
                    _("Checked %d in-progress book(s): %d progress updated, %d annotations synced."),
                    res.checked or 0,
                    res.updated_progress or 0,
                    res.updated_annotations or 0
                ),
                timeout = 3,
            })
        end)
        self._sync_in_progress = false

        if not ok_all then
            logger.warn("SpineSync: manual in-progress sync error:", run_err)
            UIManager:show(InfoMessage:new{
                text = _("Spine sync error: ") .. tostring(run_err),
                timeout = 4,
            })
        end
    end)
end

-- Background & Lifecycle Sync Helpers

function SpineSync:cancelPeriodicTask()
    if self._pending_periodic_task then
        pcall(UIManager.unschedule, UIManager, self._pending_periodic_task)
        self._pending_periodic_task = nil
    end
    self._periodic_push_scheduled = false
end

function SpineSync:cancelScheduledTasks()
    self._account_token = {} -- invalidate deferred confirmations and network callbacks
    if self._backfill_step then
        pcall(UIManager.unschedule, UIManager, self._backfill_step)
        self._backfill_step, self._sync_in_progress = nil, false
        self.state:flush()
    end
    if self._pending_net_task then
        pcall(UIManager.unschedule, UIManager, self._pending_net_task)
        self._pending_net_task = nil
    end
    self:cancelPeriodicTask()
end

function SpineSync:schedulePeriodicPush(delay_sec)
    delay_sec = tonumber(delay_sec) or PERIODIC_IDLE_DELAY_SECONDS
    if delay_sec < 1 then
        delay_sec = 1
    end
    if self._pending_periodic_task then
        pcall(UIManager.unschedule, UIManager, self._pending_periodic_task)
        self._pending_periodic_task = nil
    end
    self._periodic_push_scheduled = true
    local token = self._account_token
    local function push()
        if self._account_token ~= token or self._pending_periodic_task ~= push then return end
        self._pending_periodic_task = nil
        self._periodic_push_scheduled = false

        if not self:isAutoSyncEnabled()
            or self:getPeriodicSyncMode() == "off"
            or not self:isConfigured()
            or not self:isOnline()
            or self._sync_in_progress
        then
            return
        end

        if not self:hasActiveDocument() then
            return
        end
        local doc_hash = self:getDocumentHash()
        if not doc_hash or not self._dirty_progress_by_doc[doc_hash] then
            return
        end

        local now = os.time()
        local last_ts = self._last_periodic_push_ts[doc_hash] or 0
        local elapsed = now - last_ts
        if last_ts > 0 and elapsed >= 0 and elapsed < PERIODIC_SYNC_COOLDOWN_SECONDS then
            local wait_sec = math.max(5, PERIODIC_SYNC_COOLDOWN_SECONDS - elapsed)
            logger.dbg("SpineSync: periodic push cooldown active, rescheduling in", wait_sec)
            self:schedulePeriodicPush(wait_sec)
            return
        end

        self._sync_in_progress = true
        local ok_call, push_ok, push_res = pcall(function()
            return self:pushCurrentProgress({ auto = true, timeout = 4 })
        end)
        self._sync_in_progress = false

        self._last_periodic_push_ts[doc_hash] = os.time()
        self._periodic_pages_since_sync[doc_hash] = 0

        if not ok_call then
            logger.dbg("SpineSync: periodic progress push error:", push_ok)
        elseif not push_ok then
            logger.dbg("SpineSync: periodic progress push failed:", push_res)
        else
            logger.dbg("SpineSync: periodic progress push completed:", doc_hash)
        end
    end
    self._pending_periodic_task = push
    UIManager:scheduleIn(delay_sec, push)
end

function SpineSync:pushActiveAndSessions(reason, opts)
    opts = opts or {}
    local timeout = opts.timeout or SUSPEND_HTTP_TIMEOUT

    if self:hasActiveDocument() then
        local ok_prog, prog_err = self:pushCurrentProgress({
            timeout = timeout,
            auto = opts.auto == true,
        })
        if not ok_prog and prog_err ~= "no_document" and prog_err ~= "no_progress" then
            logger.warn("SpineSync: progress push failed (" .. tostring(reason) .. "):", prog_err)
        end

        local ok_doc, doc_err = self:syncCurrentDocument({
            timeout = timeout,
            closing = opts.closing == true,
        })
        if not ok_doc and doc_err ~= "no_document" then
            logger.warn("SpineSync: book sync failed (" .. tostring(reason) .. "):", doc_err)
        end
    end

    local ok_sess, sess_err = self:pushReadingSessions({
        timeout = timeout,
        max_batches = opts.max_batches or 2,
    })
    if not ok_sess then
        logger.warn("SpineSync: session upload failed (" .. tostring(reason) .. "):", sess_err)
    end
    if reason == "close_document" then
        local ok, err = self:pushRecentPages(true, 3)
        if not ok then logger.warn("SpineSync: page upload failed:", err) end
    end
end

local function retryAndPull(self, hash, timeout)
    if hash and self._dirty_progress_by_doc[hash] then
        self:persistPendingPageTurn(hash)
        local ok, result = self:pushCurrentProgress({ auto = true, retry = true, timeout = timeout })
        -- A rejected PUT already fetched the winner (or left the turn pending).
        if not ok or result.reason == "reconciled" then return ok, result end
    end
    return self:pullCurrentProgress({ timeout = timeout })
end

function SpineSync:pullActiveAndSweep(reason, opts)
    opts = opts or {}
    if not self:isAutoSyncEnabled() or not self:isConfigured() then
        return
    end
    if self._sync_in_progress then
        return
    end
    if not self:isOnline() then
        logger.dbg("SpineSync: offline, skipping pull (" .. tostring(reason) .. ")")
        return
    end

    local now = os.time()
    local debounce = opts.debounce or AUTO_SYNC_DEBOUNCE_SECONDS
    if opts.sweep then
        if (now - self._last_sweep_ts) < debounce then
            return
        end
    elseif self:hasActiveDocument() then
        local doc_hash = self:getDocumentHash()
        if doc_hash and (now - (self._last_pull_by_doc[doc_hash] or 0)) < debounce then
            return
        end
    end

    self._sync_in_progress = true
    if opts.sweep then
        self._last_sweep_ts = now
    end

    local ok, err = pcall(function()
        -- The file manager can outlive a reader instance. Its in-memory
        -- LuaSettings may predate the offline close (or an account switch).
        if not self:hasActiveDocument() then
            local state = LuaSettings:open(DataStorage:getSettingsDir() .. "/spine_sync_state.lua")
            if state:readSetting("active_account") ~= self.scope then return end
            self.state = state
        end
        local doc_hash = self:getDocumentHash()
        local retried, retry_err = pcall(retryClosedProgress, self, doc_hash)
        if not retried then logger.warn("SpineSync: closed progress retry error:", retry_err) end
        if self:hasActiveDocument() then
            local ok_pull, pull_err = retryAndPull(self, doc_hash, opts.timeout or 8)
            if not ok_pull and pull_err ~= "no_document" then
                logger.warn("SpineSync: progress pull failed (" .. tostring(reason) .. "):", pull_err)
            end

            local ok_doc, doc_err = self:syncCurrentDocument({
                timeout = opts.timeout or 8,
                closing = false,
            })
            if not ok_doc and doc_err ~= "no_document" then
                logger.warn("SpineSync: book sync failed (" .. tostring(reason) .. "):", doc_err)
            end

            if doc_hash then
                self._last_pull_by_doc[doc_hash] = os.time()
            end
        end

        if opts.sweep then
            local ok_sweep, sweep_err = self:syncInProgressBooks({
                auto = true,
                timeout = opts.timeout or 8,
            })
            if not ok_sweep then
                logger.warn("SpineSync: in-progress sweep failed (" .. tostring(reason) .. "):", sweep_err)
            end
        end

        if opts.sweep then
            local uploaded, page_err = self:pushRecentPages(false, 3)
            if not uploaded then logger.warn("SpineSync: page upload failed:", page_err) end
        end
        if opts.push_sessions then
            local ok_sess, sess_err = self:pushReadingSessions({
                timeout = opts.timeout or 8,
                max_batches = opts.max_batches or 2,
            })
            if not ok_sess then
                logger.warn("SpineSync: session upload failed (" .. tostring(reason) .. "):", sess_err)
            end
        end
    end)

    self._sync_in_progress = false
    if not ok then
        logger.warn("SpineSync: unexpected error during pull (" .. tostring(reason) .. "):", err)
    end
end

-- KOReader Event Hooks

function SpineSync:onReaderReady()
    if self:hasActiveDocument() then
        local doc_hash = self:getDocumentHash()
        if doc_hash then
            local ds = self.ui.doc_settings
            if self:isConfigured() and self:ownsSidecar(ds, doc_hash) and not ds:readSetting("spine_sync") then
                -- Tag ownership before offline reading. No deletion keys until
                -- a successful exchange is flushed alongside the annotations.
                ds:saveSetting("spine_sync", { scope = self.scope, document = doc_hash })
            end
            local progress, percentage = self:getCurrentProgress()
            if type(progress) == "string" and progress ~= "" then
                self._last_observed_by_doc[doc_hash] = {
                    progress = progress,
                    percentage = percentage,
                }
            end
            local saved = self:getProgressState(doc_hash)
            if saved.dirty and type(saved.pending) == "table" and not self._dirty_progress_by_doc[doc_hash] then
                self._dirty_progress_by_doc[doc_hash] = saved.pending
                self._last_page_turn_by_doc[doc_hash] = saved.last_page_turn_ts
            end
            self._periodic_pages_since_sync[doc_hash] = 0
            local pageno = self:getCurrentPageNumber(progress)
            self._last_chapter_by_doc[doc_hash] = self:getCurrentChapterKey(pageno, progress)
        end
    end

    if not self:isAutoSyncEnabled() or not self:isConfigured() then
        return
    end
    if not self:isOnline() then
        local turn = self._dirty_progress_by_doc[self:getDocumentHash()]
        if self:hasActiveDocument() and (percentageSeed(self.ui.doc_settings) or (turn and turn.winner)) then
            self:pullCurrentProgress({ offline = true, quiet = true })
        end
        return
    end
    self:pullActiveAndSweep("reader_ready", {
        sweep = false,
        debounce = AUTO_SYNC_DEBOUNCE_SECONDS,
        timeout = 8,
    })
end

function SpineSync:onPageUpdate(pageno)
    if self._applying_remote_jump then
        return
    end
    if not self:hasActiveDocument() then
        return
    end
    local doc_hash = self:getDocumentHash()
    if not doc_hash then
        return
    end
    local progress, percentage = self:getCurrentProgress()
    if type(progress) ~= "string" or progress == "" then
        return
    end

    local resolved_pageno = pageno
    if resolved_pageno == nil then
        resolved_pageno = self:getCurrentPageNumber(progress)
    end

    local prev = self._last_observed_by_doc[doc_hash]
    if type(prev) ~= "table" then
        self._last_observed_by_doc[doc_hash] = {
            progress = progress,
            percentage = percentage,
        }
        if self._last_chapter_by_doc[doc_hash] == nil then
            self._last_chapter_by_doc[doc_hash] = self:getCurrentChapterKey(resolved_pageno, progress)
        end
        return
    end

    if not self:ownsSidecar(self.ui.doc_settings, doc_hash) then return end
    if positionsDiffer(progress, percentage, prev.progress, prev.percentage) then
        self._last_observed_by_doc[doc_hash] = {
            progress = progress,
            percentage = percentage,
        }
        self._last_page_turn_by_doc[doc_hash] = os.time()
        self._dirty_progress_by_doc[doc_hash] = self._last_observed_by_doc[doc_hash]
        if percentageSeed(self.ui.doc_settings) then self.ui.doc_settings:delSetting("spine_progress_seed") end

        local pages_since = (self._periodic_pages_since_sync[doc_hash] or 0) + 1
        self._periodic_pages_since_sync[doc_hash] = pages_since

        local prev_chapter = self._last_chapter_by_doc[doc_hash]
        local cur_chapter = self:getCurrentChapterKey(resolved_pageno, progress)
        local chapter_changed = (prev_chapter ~= nil and cur_chapter ~= nil and cur_chapter ~= prev_chapter)
        if cur_chapter ~= nil then
            self._last_chapter_by_doc[doc_hash] = cur_chapter
        end

        if self:isAutoSyncEnabled() and self:isConfigured() then
            local mode = self:getPeriodicSyncMode()
            if mode ~= "off" then
                local interval = self:getPeriodicSyncPages()
                local threshold_met = false
                if mode == "pages" then
                    threshold_met = pages_since >= interval
                elseif mode == "chapter" then
                    threshold_met = chapter_changed
                elseif mode == "both" then
                    threshold_met = (pages_since >= interval) or chapter_changed
                end

                if (threshold_met or self._periodic_push_scheduled) and self:isOnline() then
                    self:schedulePeriodicPush(PERIODIC_IDLE_DELAY_SECONDS)
                end
            end
        end
    end
end

-- Resume and NetworkConnected often arrive together. Use one passive task;
-- never ask the network manager to bring up Wi-Fi on this path.
local function scheduleNetworkSync(self, connected_event)
    if self._suspended or not self:isConfigured() then return end
    if not self:isAutoSyncEnabled() and not self:isAutoSyncShelfEnabled()
        and not (connected_event and self:isPassiveUpdateCheckDue()) then return end
    if self._pending_net_task then
        pcall(UIManager.unschedule, UIManager, self._pending_net_task)
    end
    local token, remaining = self._account_token, RESUME_CONNECTIVITY_CHECKS
    local function check()
        if self._account_token ~= token or self._pending_net_task ~= check then return end
        self._pending_net_task = nil
        if not self:isConfigured() then return end
        if not self:isOnline() then
            remaining = remaining - 1
            if remaining > 0 then
                self._pending_net_task = check
                UIManager:scheduleIn(NETWORK_SETTLE_DELAY_SECONDS, check)
            end
            return
        end
        if self:isAutoSyncEnabled() then
            self:pullActiveAndSweep(connected_event and "network_connected" or "resume", {
                sweep = true,
                push_sessions = connected_event,
                debounce = AUTO_SYNC_DEBOUNCE_SECONDS,
                timeout = 8,
                max_batches = 2,
            })
        end
        if self:isAutoSyncShelfEnabled() and self:isOnline() then
            self:syncShelfToDevice({
                interactive = false,
                debounce = connected_event and SHELF_SYNC_CONNECT_DEBOUNCE_SECONDS or SHELF_SYNC_RESUME_DEBOUNCE_SECONDS,
            })
        end
        if connected_event and self:isOnline() and self:isPassiveUpdateCheckDue() then
            self:checkForPluginUpdate({
                interactive = false,
                respect_interval = true,
                timeout = 8,
            })
        end
    end
    self._pending_net_task = check
    UIManager:scheduleIn(NETWORK_SETTLE_DELAY_SECONDS, check)
end

function SpineSync:onNetworkConnected()
    scheduleNetworkSync(self, true)
end

function SpineSync:onResume()
    self:cancelScheduledTasks()
    self._suspended = false
    scheduleNetworkSync(self, false)
end

function SpineSync:onSaveSettings()
    self:persistPendingPageTurn()
end

function SpineSync:onCloseDocument()
    self._progress_prompt = nil
    self:cancelScheduledTasks()
    local doc_hash = self:getDocumentHash()
    if not self:isAutoSyncEnabled() or not self:isConfigured() then
        self:persistPendingPageTurn(doc_hash)
        return
    end
    rememberSummary(self, doc_hash)
    if self._sync_in_progress then
        self:persistPendingPageTurn(doc_hash)
        return
    end
    if not self:isOnline() then
        logger.dbg("SpineSync: offline, skipping close sync")
        self:persistPendingPageTurn(doc_hash)
        return
    end

    local now = os.time()
    if doc_hash and not summaryKey(self.ui.doc_settings) and not self._dirty_progress_by_doc[doc_hash]
        and (now - (self._last_sync_by_doc[doc_hash] or 0)) < CLOSE_SYNC_DEBOUNCE_SECONDS then
        self:persistPendingPageTurn(doc_hash)
        return
    end

    self._sync_in_progress = true
    self._last_auto_sync_ts = now
    local ok, err = pcall(function()
        self:pushActiveAndSessions("close_document", {
            closing = true,
            auto = true,
            timeout = SUSPEND_HTTP_TIMEOUT,
            max_batches = 2,
        })
    end)
    self._sync_in_progress = false
    self:persistPendingPageTurn(doc_hash)
    if not ok then
        logger.warn("SpineSync: unexpected error during close sync:", err)
    end
end

function SpineSync:onSuspend()
    self:cancelScheduledTasks()
    self._suspended = true
    local doc_hash = self:getDocumentHash()
    -- A device may sleep before the connection callback ever runs.
    self:persistPendingPageTurn(doc_hash)
    if not self:isAutoSyncEnabled() or not self:isConfigured() or self._sync_in_progress then return end

    local function push(reason)
        self._sync_in_progress = true
        self._last_auto_sync_ts = os.time()
        local ok, err = pcall(self.pushActiveAndSessions, self, reason, {
            closing = false, auto = true, timeout = SUSPEND_HTTP_TIMEOUT, max_batches = 2,
        })
        self._sync_in_progress = false
        if not ok then
            logger.warn("SpineSync: unexpected error during suspend sync:", err)
        end
    end

    if self:isOnline() then return push("suspend") end
    if not self:isEnableWifiOnSleepEnabled() or NetworkMgr.pending_connection
        or NetworkMgr.pending_connectivity_check then return end
    local known, on = pcall(NetworkMgr.isWifiOn, NetworkMgr)
    if not known or on ~= false then return end

    -- A synchronous callback may precede the return value. Only an accepted
    -- request AND its connection callback grant ownership of the radio.
    local token, accepted, connected = self._account_token, false, false
    local function ready()
        connected = true
        if not accepted or token ~= self._account_token then return end
        accepted = false
        if self:isConfigured() and self:isAutoSyncEnabled() and not self._sync_in_progress and self:isOnline() then
            push("suspend_wifi_wake")
        end
        if token == self._account_token then pcall(NetworkMgr.disableWifi, NetworkMgr, nil, false) end
    end
    local ok, result = pcall(NetworkMgr.enableWifi, NetworkMgr, ready, false)
    accepted = ok and result == true
    if connected then ready() end
end

return SpineSync
