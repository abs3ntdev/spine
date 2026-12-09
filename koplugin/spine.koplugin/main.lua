-- Spine Sync plugin for KOReader
-- Bidirectional highlights & bookmarks sync + reading session upload to Spine.

local DataStorage = require("datastorage")
local InfoMessage = require("ui/widget/infomessage")
local LuaSettings = require("luasettings")
local MultiInputDialog = require("ui/widget/multiinputdialog")
local UIManager = require("ui/uimanager")
local WidgetContainer = require("ui/widget/container/widgetcontainer")
local logger = require("logger")
local util = require("util")
local _ = require("gettext")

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

local ok_md5, md5_mod = pcall(require, "ffi/MD5")
if not ok_md5 then
    ok_md5, md5_mod = pcall(require, "md5")
end
if not ok_md5 then
    md5_mod = nil
end

local PLUGIN_VERSION = "0.1.0"
local SESSION_GAP_SECONDS = 300 -- 5 minutes between consecutive page turns
local MAX_SESSIONS_PER_BATCH = 20
local MAX_SENT_SESSION_ENTRIES = 5000
local SESSION_LOOKBACK_DAYS = 90
local AUTO_SYNC_DEBOUNCE_SECONDS = 15
local CLOSE_SYNC_DEBOUNCE_SECONDS = 5
local NETWORK_SETTLE_DELAY_SECONDS = 2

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

local function md5Hex(str)
    str = tostring(str or "")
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

local function getPluginDir(self)
    if self and type(self.path) == "string" and self.path ~= "" then
        return self.path
    end
    local info = debug.getinfo(1, "S")
    if info and type(info.source) == "string" then
        local dir = info.source:match("^@(.+)/[^/]+$")
        if dir then
            return dir
        end
    end
    return nil
end

local function loadBundledConfig(self)
    local dir = getPluginDir(self)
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

function SpineSync:init()
    self._sync_in_progress = false
    self._last_auto_sync_ts = 0
    self._last_sync_by_doc = {}
    self._pending_net_task = nil

    self:loadSettings()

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

        local current_user = trim(self.settings:readSetting("username"))
        if current_user == "" and type(bundled.username) == "string" and trim(bundled.username) ~= "" then
            self.settings:saveSetting("username", trim(bundled.username))
            dirty = true
        end

        local current_key = trim(self.settings:readSetting("auth_key"))
        if current_key == "" and type(bundled.password) == "string" and bundled.password ~= "" then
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

    if dirty then
        self.settings:flush()
    end
end

function SpineSync:getServerURL()
    return normalizeServerURL(self.settings and self.settings:readSetting("server_url") or "")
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

function SpineSync:isConfigured()
    return isValidHTTPURL(self:getServerURL())
        and self:getUsername() ~= ""
        and self:getAuthKey() ~= ""
end

function SpineSync:getDeviceID()
    if G_reader_settings and type(G_reader_settings.readSetting) == "function" then
        local global_id = G_reader_settings:readSetting("device_id")
        if type(global_id) == "string" and global_id ~= "" then
            return global_id
        end
    end
    local local_id = self.settings and self.settings:readSetting("device_id")
    if type(local_id) == "string" and local_id ~= "" then
        return local_id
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

function SpineSync:isOnline()
    if NetworkMgr and type(NetworkMgr.isOnline) == "function" then
        local ok, online = pcall(NetworkMgr.isOnline, NetworkMgr)
        if ok then
            return online == true
        end
    end
    return true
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
        body_str = encoded
    end

    local headers = {
        ["Accept"] = "application/json",
        ["x-auth-user"] = self:getUsername(),
        ["x-auth-key"] = self:getAuthKey(),
        ["User-Agent"] = "SpineSync-KOReader/" .. PLUGIN_VERSION,
    }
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
    return {
        {
            text = _("Configure server & credentials"),
            keep_menu_open = true,
            callback = function()
                self:showConfigDialog()
            end,
        },
        {
            text = _("Auto-sync on close & suspend"),
            checked_func = function()
                return self:isAutoSyncEnabled()
            end,
            callback = function()
                local next_val = not self:isAutoSyncEnabled()
                self.settings:saveSetting("auto_sync", next_val)
                self.settings:flush()
            end,
        },
        {
            text = _("Sync current book now"),
            callback = function()
                self:manualSync()
            end,
        },
        {
            text = _("Test connection"),
            keep_menu_open = true,
            callback = function()
                self:testConnection()
            end,
        },
    }
end

function SpineSync:showConfigDialog()
    local has_key = self:getAuthKey() ~= ""
    local dialog
    dialog = MultiInputDialog:new{
        title = _("Spine Sync Settings"),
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

                        if new_url ~= "" and not isValidHTTPURL(new_url) then
                            UIManager:show(InfoMessage:new{
                                text = _("Server URL must start with http:// or https://"),
                                timeout = 4,
                            })
                            return
                        end

                        self.settings:saveSetting("server_url", new_url)
                        self.settings:saveSetting("username", new_user)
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
                        end
                        self.settings:flush()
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

function SpineSync:runWithNetwork(action)
    if self:isOnline() then
        action()
        return
    end
    if NetworkMgr and type(NetworkMgr.runWhenOnline) == "function" then
        NetworkMgr:runWhenOnline(action)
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

function SpineSync:getDocSyncState(doc_hash)
    local docs = self.state:readSetting("docs")
    if type(docs) ~= "table" then
        return { annotation_keys = {}, bookmark_keys = {} }
    end
    local entry = docs[doc_hash]
    if type(entry) ~= "table" then
        return { annotation_keys = {}, bookmark_keys = {} }
    end
    return {
        annotation_keys = uniqueKeys(entry.annotation_keys),
        bookmark_keys = uniqueKeys(entry.bookmark_keys),
    }
end

function SpineSync:saveDocSyncState(doc_hash, annotation_keys, bookmark_keys)
    local docs = self.state:readSetting("docs")
    if type(docs) ~= "table" then
        docs = {}
    end
    docs[doc_hash] = {
        annotation_keys = uniqueKeys(annotation_keys),
        bookmark_keys = uniqueKeys(bookmark_keys),
    }
    self.state:saveSetting("docs", docs)
    self.state:flush()
end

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

function SpineSync:persistLocalAnnotations(annotations, refresh_ui)
    if self.ui and self.ui.annotation then
        self.ui.annotation.annotations = annotations
    end
    if self.ui and self.ui.doc_settings and type(self.ui.doc_settings.saveSetting) == "function" then
        self.ui.doc_settings:saveSetting("annotations", annotations)
        if type(self.ui.doc_settings.flush) == "function" then
            pcall(self.ui.doc_settings.flush, self.ui.doc_settings)
        end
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
    local local_bm_by_key = {}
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
                entry.page = entry.page or remote.pos0
                entry.text = type(remote.text) == "string" and remote.text or ""
                if type(remote.note) == "string" and remote.note ~= "" then
                    entry.note = remote.note
                else
                    entry.note = nil
                end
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
                local dt = type(remote.datetime) == "string" and remote.datetime ~= ""
                    and remote.datetime or os.date("%Y-%m-%d %H:%M:%S")
                local rkey = (type(remote.key) == "string" and remote.key ~= "")
                    and remote.key or md5Hex(dt .. "|" .. remote.pos)
                local existing = local_bm_by_key[rkey]
                    or local_bm_by_key[md5Hex(dt .. "|" .. remote.pos)]
                local entry = existing or {}

                entry._spine_key = rkey
                entry.datetime = dt
                entry.pos0 = remote.pos
                entry.page = remote.pos
                entry.drawer = nil
                if type(remote.note) == "string" and remote.note ~= "" then
                    entry.note = remote.note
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

function SpineSync:collectCurrentKeys(annotations)
    local ann_keys = {}
    local bm_keys = {}
    for _, item in ipairs(annotations) do
        if isHighlightItem(item) then
            table.insert(ann_keys, annotationKeyForItem(item))
        else
            local pos = getBookmarkPos(item)
            if pos then
                table.insert(bm_keys, bookmarkKeyForItem(item, pos))
            end
        end
    end
    return uniqueKeys(ann_keys), uniqueKeys(bm_keys)
end

function SpineSync:syncCurrentDocument(opts)
    opts = opts or {}
    local doc_hash = self:getDocumentHash()
    if not doc_hash then
        return false, "no_document"
    end

    local annotations = self:getLocalAnnotationsList()
    local doc_state = self:getDocSyncState(doc_hash)
    local local_ann, local_bm = self:extractLocalPayload(annotations)

    local payload = {
        device_id = self:getDeviceID(),
        known_annotation_keys = jsonArrayOrNil(doc_state.annotation_keys),
        annotations = jsonArrayOrNil(local_ann),
        known_bookmark_keys = jsonArrayOrNil(doc_state.bookmark_keys),
        bookmarks = jsonArrayOrNil(local_bm),
    }

    local url = self:getServerURL() .. "/api/v1/koreader/sync/" .. doc_hash
    local status, resp, err = self:httpRequest("POST", url, payload, opts.timeout or 15)
    if err then
        return false, err
    end
    if status == 401 or status == 403 then
        return false, "Authentication failed (HTTP " .. tostring(status) .. ")"
    end
    if status ~= 200 or type(resp) ~= "table" then
        return false, "Sync failed (HTTP " .. tostring(status) .. ")"
    end

    if resp.matched == false then
        logger.dbg("SpineSync: document not matched in Spine library:", doc_hash)
        return true, { matched = false }
    end

    local changed, stats = self:applyRemoteChanges(annotations, resp)
    if changed then
        self:persistLocalAnnotations(annotations, not opts.closing)
    end

    local final_ann_keys, final_bm_keys = self:collectCurrentKeys(annotations)
    self:saveDocSyncState(doc_hash, final_ann_keys, final_bm_keys)
    self._last_sync_by_doc[doc_hash] = os.time()

    stats.matched = true
    stats.uploaded_annotations = #local_ann
    stats.uploaded_bookmarks = #local_bm
    return true, stats
end

function SpineSync:getSentSessionsMap()
    local sent = self.state:readSetting("sent_sessions")
    if type(sent) ~= "table" then
        return {}
    end
    return sent
end

function SpineSync:saveSentSessionsMap(sent)
    -- Prune oldest entries if map grows past limit.
    local count = 0
    for _ in pairs(sent) do
        count = count + 1
    end
    if count > MAX_SENT_SESSION_ENTRIES then
        local entries = {}
        for k, ts in pairs(sent) do
            table.insert(entries, { key = k, ts = tonumber(ts) or 0 })
        end
        table.sort(entries, function(a, b)
            return a.ts > b.ts
        end)
        local pruned = {}
        for i = 1, math.min(#entries, MAX_SENT_SESSION_ENTRIES) do
            pruned[entries[i].key] = entries[i].ts
        end
        sent = pruned
    end
    self.state:saveSetting("sent_sessions", sent)
    self.state:flush()
end

function SpineSync:readUnsentSessions()
    local db_path = DataStorage:getSettingsDir() .. "/statistics.sqlite3"
    local f = io.open(db_path, "r")
    if not f then
        return {}
    end
    f:close()

    local SQ3 = openSQLite()
    if not SQ3 then
        logger.warn("SpineSync: sqlite3 module unavailable; skipping reading sessions")
        return {}
    end

    local ok_open, conn = pcall(SQ3.open, db_path, "ro")
    if not ok_open or not conn then
        ok_open, conn = pcall(SQ3.open, db_path)
    end
    if not ok_open or not conn then
        logger.warn("SpineSync: could not open statistics.sqlite3:", conn)
        return {}
    end

    local cutoff_ts = math.floor(os.time() - SESSION_LOOKBACK_DAYS * 86400)
    if cutoff_ts < 0 then
        cutoff_ts = 0
    end

    local sessions = {}
    local ok_query, query_err = pcall(function()
        local sql = string.format([[
            SELECT b.md5, p.start_time, p.duration
            FROM page_stat_data p
            JOIN book b ON b.id = p.id_book
            WHERE b.md5 IS NOT NULL
              AND length(b.md5) = 32
              AND p.start_time >= %d
              AND p.duration > 0
            ORDER BY b.md5 ASC, p.start_time ASC
        ]], cutoff_ts)

        local stmt = conn:prepare(sql)
        if not stmt then
            return
        end

        local cur = nil
        local function flushCurrent()
            if cur and cur.seconds > 0 then
                table.insert(sessions, cur)
            end
            cur = nil
        end

        local ok_step, step_err = pcall(function()
            while true do
                local row = stmt:step()
                if not row then
                    break
                end
                local raw_md5 = tostring(row[1] or "")
                local start_ts = math.floor(tonumber(row[2]) or 0)
                local dur = math.floor(tonumber(row[3]) or 0)

                if #raw_md5 == 32 and raw_md5:match("^[0-9a-fA-F]+$") and start_ts > 0 and dur > 0 then
                    local doc_md5 = raw_md5:lower()
                    local row_end = start_ts + dur
                    if cur and cur.document == doc_md5 and (start_ts - cur.ended_at) <= SESSION_GAP_SECONDS then
                        cur.seconds = cur.seconds + dur
                        if row_end > cur.ended_at then
                            cur.ended_at = row_end
                        end
                    else
                        flushCurrent()
                        cur = {
                            document = doc_md5,
                            started_at = start_ts,
                            ended_at = row_end,
                            seconds = dur,
                        }
                    end
                end
            end
        end)

        flushCurrent()
        pcall(stmt.close, stmt)
        if not ok_step then
            error(step_err)
        end
    end)

    pcall(conn.close, conn)

    if not ok_query then
        logger.warn("SpineSync: error reading statistics.sqlite3:", query_err)
        return {}
    end

    local device_id = self:getDeviceID()
    local sent = self:getSentSessionsMap()
    local unsent = {}

    for _, s in ipairs(sessions) do
        local prefix = md5Hex(device_id .. "|" .. s.document):sub(1, 12)
        local sid = string.format("ko-%s-%d", prefix, s.started_at)
        if not sent[sid] then
            table.insert(unsent, {
                session_id = sid,
                document = s.document,
                started_at = s.started_at,
                ended_at = s.ended_at,
                seconds = s.seconds,
                utc_offset_minutes = getUtcOffsetMinutes(s.started_at),
            })
        end
    end

    table.sort(unsent, function(a, b)
        return a.started_at < b.started_at
    end)

    return unsent
end

function SpineSync:pushReadingSessions(opts)
    opts = opts or {}
    local unsent = self:readUnsentSessions()
    if #unsent == 0 then
        return true, 0
    end

    local sent = self:getSentSessionsMap()
    local device_id = self:getDeviceID()
    local url = self:getServerURL() .. "/api/v1/stats/sessions"
    local max_batches = opts.max_batches or 5
    local total_accepted = 0
    local batch_num = 0
    local idx = 1

    while idx <= #unsent and batch_num < max_batches do
        batch_num = batch_num + 1
        local batch = {}
        local ended_by_id = {}
        local last_idx = math.min(idx + MAX_SESSIONS_PER_BATCH - 1, #unsent)
        for i = idx, last_idx do
            table.insert(batch, unsent[i])
            ended_by_id[unsent[i].session_id] = unsent[i].ended_at
        end
        idx = last_idx + 1

        local payload = {
            device_id = device_id,
            items = jsonArrayOrNil(batch),
        }

        local status, resp, err = self:httpRequest("PUT", url, payload, opts.timeout or 15)
        if err then
            return false, err, total_accepted
        end
        if status == 401 or status == 403 then
            return false, "Authentication failed (HTTP " .. tostring(status) .. ")", total_accepted
        end
        if status ~= 200 or type(resp) ~= "table" then
            return false, "Session upload failed (HTTP " .. tostring(status) .. ")", total_accepted
        end

        local accepted = resp.accepted_session_ids
        if type(accepted) == "table" then
            local any_saved = false
            for _, sid in ipairs(accepted) do
                if type(sid) == "string" and sid ~= "" then
                    sent[sid] = ended_by_id[sid] or os.time()
                    total_accepted = total_accepted + 1
                    any_saved = true
                end
            end
            if any_saved then
                self:saveSentSessionsMap(sent)
            end
        end
    end

    return true, total_accepted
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
                local ok_doc, doc_res = self:syncCurrentDocument({ timeout = 15, closing = false })
                if not ok_doc then
                    had_error = true
                    table.insert(lines, _("Book sync failed: ") .. tostring(doc_res))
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

            local ok_sess, sess_res = self:pushReadingSessions({ timeout = 15, max_batches = 10 })
            if not ok_sess then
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

function SpineSync:runSilentSync(reason, opts)
    opts = opts or {}
    if not self:isAutoSyncEnabled() or not self:isConfigured() then
        return
    end
    if self._sync_in_progress then
        return
    end
    if not self:isOnline() then
        logger.dbg("SpineSync: offline, skipping silent sync:", reason)
        return
    end

    local now = os.time()
    local debounce = opts.debounce or AUTO_SYNC_DEBOUNCE_SECONDS
    if opts.closing then
        local doc_hash = self:getDocumentHash()
        if doc_hash and (now - (self._last_sync_by_doc[doc_hash] or 0)) < debounce then
            return
        end
    else
        if (now - self._last_auto_sync_ts) < debounce then
            return
        end
    end

    self._sync_in_progress = true
    self._last_auto_sync_ts = now

    local ok, err = pcall(function()
        if self:hasActiveDocument() then
            local ok_doc, doc_err = self:syncCurrentDocument({
                timeout = opts.timeout or 6,
                closing = opts.closing == true,
            })
            if not ok_doc and doc_err ~= "no_document" then
                logger.warn("SpineSync: silent book sync failed (" .. tostring(reason) .. "):", doc_err)
            end
        end

        local ok_sess, sess_err = self:pushReadingSessions({
            timeout = opts.timeout or 6,
            max_batches = opts.max_batches or 2,
        })
        if not ok_sess then
            logger.warn("SpineSync: silent session upload failed (" .. tostring(reason) .. "):", sess_err)
        end
    end)

    self._sync_in_progress = false
    if not ok then
        logger.warn("SpineSync: unexpected error during silent sync (" .. tostring(reason) .. "):", err)
    end
end

function SpineSync:onCloseDocument()
    if self._pending_net_task then
        pcall(UIManager.unschedule, UIManager, self._pending_net_task)
        self._pending_net_task = nil
    end
    self:runSilentSync("close_document", {
        closing = true,
        debounce = CLOSE_SYNC_DEBOUNCE_SECONDS,
        timeout = 5,
        max_batches = 2,
    })
end

function SpineSync:onSuspend()
    self:runSilentSync("suspend", {
        closing = false,
        debounce = AUTO_SYNC_DEBOUNCE_SECONDS,
        timeout = 5,
        max_batches = 2,
    })
end

function SpineSync:onNetworkConnected()
    if not self:isAutoSyncEnabled() or not self:isConfigured() then
        return
    end
    if self._pending_net_task then
        pcall(UIManager.unschedule, UIManager, self._pending_net_task)
        self._pending_net_task = nil
    end
    self._pending_net_task = function()
        self._pending_net_task = nil
        self:runSilentSync("network_connected", {
            closing = false,
            debounce = AUTO_SYNC_DEBOUNCE_SECONDS,
            timeout = 8,
            max_batches = 2,
        })
    end
    UIManager:scheduleIn(NETWORK_SETTLE_DELAY_SECONDS, self._pending_net_task)
end

return SpineSync
