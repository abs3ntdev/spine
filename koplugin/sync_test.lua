-- From koplugin/: luajit sync_test.lua. Uses system SQLite, no device, network or Lua rocks.
local path, hash, other = '/books/Test.epub', ('a'):rep(32), ('b'):rep(32)
local opds_path, config_path = '/settings/opds.lua', '/settings/spine_sync.lua'
local disk, files, history, now, rows, fail_sidecar
local function copy(t)
    if type(t) ~= 'table' then return t end
    local out = {}
    for k, v in pairs(t) do out[k] = copy(v) end
    return out
end

-- Settings reads return live tables; only a successful flush survives a restart.
local function open(_, name)
    local data = copy(disk[name] or {})
    return {
        fail = name == path and fail_sidecar,
        readSetting = function(_, k, default)
            if data[k] == nil then data[k] = default end
            return data[k]
        end,
        saveSetting = function(_, k, v) data[k] = v end,
        delSetting = function(_, k) data[k] = nil end,
        flush = function(self)
            if self.fail == 'throw' then error('disk full') end
            if self.fail == 'false' then return false end
            if self.fail == 'nil' then return nil end
            disk[name] = copy(data)
            if self.fail == 'void_success' then return end
            return name
        end,
    }
end

local function noop() end
local function identity(x) return x end
local function second(_, x) return x end
local mods = package.loaded
mods.datastorage = { getSettingsDir = function() return '/settings' end }
mods.luasettings, mods.docsettings = { open = open }, { open = open }
mods['ui/widget/container/widgetcontainer'] = { extend = second }
mods['ui/widget/infomessage'], mods['ui/widget/multiinputdialog'] = { new = second }, {}
local shown, tasks
mods['ui/event'] = { new = function(_, name, value) return { name = name, value = value } end }
mods['ui/widget/confirmbox'], mods['ui/widget/menu'] = { new = second }, { new = second }
mods['ui/uimanager'] = { show = function(_, widget) shown = widget end, close = noop,
    scheduleIn = function(_, _, task) table.insert(tasks, task) end,
    unschedule = function(_, task)
        for i, t in ipairs(tasks) do if task == t then table.remove(tasks, i); break end end
    end }
mods.logger = { dbg = noop, warn = noop, info = noop }
mods.gettext = identity
mods['ffi/MD5'] = { sumhexa = identity }
mods.util = { partialMD5 = function(p) return files[p] and files[p].digest end }
mods['libs/libkoreader-lfs'] = {
    mkdir = noop,
    attributes = function(p, key)
        if p == '/books' then return 'directory' end
        if not files[p] then return nil end
        local a = { mode = 'file', size = files[p].size, modification = 1 }
        return key and a[key] or a
    end,
}
local sqlite = dofile('stats_fixture.lua')
mods['lua-ljsqlite3/init'] = { open = function(_, mode)
    if rows == false and mode == 'ro' then error('database unavailable') end
    return sqlite(rows or {})
end }
io.open = function(p, mode)
    if mode == 'wb' then return { close = noop } end
    if rows == nil then return nil, 'not found', 2 end
    if p == '/settings/statistics.sqlite3' then return { close = noop } end
end
local realTime = os.time
os.time = function(t) return t and realTime(t) or now end
os.rename = function(a, b) files[b], files[a] = files[a], nil; return true end
os.remove = function(p) files[p] = nil end
local request
mods['ssl.https'] = { request = function(req) request = req; return 1, 200 end }
mods.ltn12 = { sink = { table = noop, file = noop } }
mods.json = {}
local net, device = {}, {}
mods['ui/network/manager'], mods.device = net, device
mods.socket = { sleep = function() error('blocking wait') end }
local Spine = dofile('spine.koplugin/main.lua')
local function reader(closed, file)
    file = file or path
    local ds = open(nil, file)
    local ui = { document = { file = file }, doc_settings = ds,
        annotation = { annotations = ds:readSetting('annotations') or {} } }
    local s = setmetatable({ ui = not closed and ui or nil }, { __index = Spine })
    s:init()
    s.isOnline = function() return false end
    s.httpRequest = function() error('unexpected HTTP request') end
    s.jumpToRemoteProgress = function(_, xp, pct)
        ds:saveSetting('last_xpointer', xp)
        ds:saveSetting('percent_finished', pct)
        return true
    end
    return s, ds
end

local n, failures = 0, 0
local function test(name, fn)
    for k in pairs(net) do net[k] = nil end
    for k in pairs(device) do device[k] = nil end
    shown, tasks = nil, {}
    now, rows, history, fail_sidecar = 1700000000, {}, { { file = path } }, nil
    mods.readhistory = { hist = history }
    files = { [path] = { digest = hash, size = 100 } }
    disk = {
        [config_path] = { server_url = 'https://one', username = 'alice', auth_key = 'key',
            device_id = 'reader', download_dir = '/books' },
        [path] = { last_xpointer = '/body/1', percent_finished = 0.1 },
    }
    G_reader_settings = open(nil, '/settings/reader.lua')
    n = n + 1
    local ok, err = xpcall(fn, debug.traceback)
    if not ok then failures = failures + 1; print(name, err) end
end

test('only authenticated Spine JSON and downloads identify the device; no credential forwarding', function()
    local s = reader(true)
    for _, download in ipairs({ false, true }) do
        local function headers(url)
            request = nil
            if download then s:httpDownloadFile(url, path) else Spine.httpRequest(s, 'GET', url) end
            assert(request and request.url == url)
            return request.headers
        end
        local url = 'https://one/api/v1/book'
        local h = headers(url)
        assert(h['X-Spine-Device-ID'] == 'reader' and h['x-auth-key'] == 'key')
        assert(request.redirect == false, 'redirect could forward private headers')
        for _, external in ipairs({'https://one.example/api', 'https://one@outside/api', 'https://one:8000/api'}) do
            h = headers(external)
            assert(not h['X-Spine-Device-ID'] and not h['x-auth-user'] and not h['x-auth-key'])
        end
        s.settings:saveSetting('auth_key', '')
        assert(not headers(url)['X-Spine-Device-ID'])
        s.settings:saveSetting('auth_key', 'key')
        s.getDeviceID = function() return 'id\r\nInjected: value' end
        assert(not headers(url)['X-Spine-Device-ID'])
        s.getDeviceID = nil
    end
end)

local catalog = 'https://one/opds'
test('automatic registration repairs an obsolete marker without resetting other OPDS state', function()
    disk[config_path].opds_url, disk[config_path].opds_registered_url = catalog, catalog
    disk[opds_path] = { servers = { { title = 'Other', url = 'https://other', sync = true } },
        pending_syncs = { { file = 'pending.epub' } } }
    reader(true)
    local saved = disk[opds_path]
    assert(#saved.servers == 2 and saved.servers[2].title == 'Spine' and saved.servers[2].url == catalog,
        'marker hid the missing catalog')
    assert(saved.servers[1].sync and saved.pending_syncs[1].file == 'pending.epub')
    reader(true)
    assert(#disk[opds_path].servers == 2)
end)

test('first registration keeps KOReader defaults without modifying the template', function()
    local s = reader()
    local defaults = { { title = 'Default', url = 'https://default' } }
    s.ui.opds = { default_servers = defaults, loadSettings = function(self)
        self.settings = open(nil, opds_path)
        self.servers = self.settings:readSetting('servers', self.default_servers)
    end }
    assert(s:registerOpdsCatalog(true))
    local saved = disk[opds_path].servers
    assert(#defaults == 1 and #saved == 2 and saved[1].title == 'Default' and saved[2].url == catalog)
    assert(disk[config_path].opds_registered_url == catalog)
    assert(not G_reader_settings:readSetting('opds_servers'), 'wrote obsolete global catalog')
end)

test('failed OPDS writes leave live catalog and marker retryable; retry refreshes root', function()
    local s = reader()
    local settings = open(nil, opds_path)
    local servers = { { title = 'Spine', url = 'https://old', sync = true, sync_dir = '/sync', username = 'joe' } }
    settings:saveSetting('servers', servers)
    local browser = { servers = servers, paths = {}, genItemTableFromRoot = function(self)
        return { { url = self.servers[1].url } }
    end, switchItemTable = function(self, _, items) self.item_table = items end }
    s.ui.opds = { settings = settings, servers = servers, opds_browser = browser }
    for _, mode in ipairs({'throw', 'false', 'nil'}) do
        settings.fail = mode
        assert(not s:registerOpdsCatalog(true))
        assert(not s.settings:readSetting('opds_registered_url') and not disk[opds_path])
        assert(settings:readSetting('servers')[1].url == 'https://old' and browser.servers[1].url == 'https://old')
    end
    settings.fail = 'void_success'
    assert(s:registerOpdsCatalog(true))
    local saved = disk[opds_path].servers
    assert(#saved == 1 and saved[1].url == catalog and saved[1].sync and saved[1].sync_dir == '/sync')
    assert(saved[1].username == 'joe' and browser.item_table[1].url == catalog)
    assert(browser.servers == s.ui.opds.servers and browser.servers == settings:readSetting('servers'))
end)

local ann = { key = 'ann', datetime = '2026-01-01 00:00:00', pos0 = '/body/a', pos1 = '/body/b', text = 'quote' }
local bm = { key = 'bm', pos = '/body/c', note = 'bookmark' }
local function snapshot()
    return 200, { matched = true, annotations = { upsert = { ann } }, bookmarks = { upsert = { bm } } }
end
local function noDeletes(p)
    assert(#(p.known_annotation_keys or {}) == 0 and #(p.known_bookmark_keys or {}) == 0, 'unsafe deletion baseline')
end

test('bookmark edits keep creation identity, accept the server winner and survive legacy echoes', function()
    local created, edited, winner = ann.datetime, '2026-01-02 03:04:05', '2026-01-03 04:05:06'
    disk[path].annotations = { { page = bm.pos, datetime = created, note = 'local', datetime_updated = edited } }
    local s, key = reader(), nil
    s.httpRequest = function(_, _, _, p)
        local b = p.bookmarks[1]
        assert(b.datetime == created and b.datetime_updated == edited, 'missing bookmark edit time')
        key = b.key
        return 200, { matched = true, bookmarks = { upsert = {
            { key = key, datetime = created, datetime_updated = winner, pos = bm.pos, note = 'winner' },
            { key = 'legacy', datetime = created, pos = '/other', note = 'legacy' },
        } } }
    end
    local ok, receipt = s:syncCurrentDocument()
    assert(ok and receipt.uploaded_bookmarks == 1, 'counted a remote bookmark as uploaded')
    local list = disk[path].annotations
    assert(#list == 2 and list[1].note == 'winner' and list[1].datetime_updated == winner)
    s = reader()
    s.httpRequest = function(_, _, _, p)
        local b = p.bookmarks[1]
        assert(b.key == key and b.datetime == created and b.datetime_updated == winner)
        assert(not p.bookmarks[2].datetime_updated)
        return 200, { matched = true, bookmarks = { upsert = { { key = key, pos = bm.pos, note = 'legacy edit' } } } }
    end
    assert(s:syncCurrentDocument())
    local b = disk[path].annotations[1]
    assert(b.datetime == created and b.datetime_updated == winner and b.note == 'legacy edit')
end)

test('same-position server winner replaces stale identity and a cleared note stays cleared', function()
    local s = reader()
    s.httpRequest = snapshot
    assert(s:syncCurrentDocument())
    local edited = '2026-02-01 00:00:00'
    s.httpRequest = function()
        return 200, { matched = true, bookmarks = { upsert = {
            { key = 'winner', pos = bm.pos, datetime = ann.datetime, datetime_updated = edited, note = '' },
        } } }
    end
    assert(s:syncCurrentDocument())
    s.httpRequest = function(_, _, _, p)
        assert(#p.bookmarks == 1 and p.bookmarks[1].key == 'winner', 'duplicated position winner')
        assert(p.bookmarks[1].datetime_updated == edited and p.bookmarks[1].note == '', 'resent stale note')
        return 200, { matched = true }
    end
    assert(s:syncCurrentDocument())
end)

test('moved highlight and bookmark get local pages and order before dogear refresh', function()
    disk[path].annotations = { { _spine_key = 'ann', page = '/old', pos0 = '/old', pos1 = '/end', drawer = 'lighten' } }
    local s, ds = reader()
    local pages, dogear = { [ann.pos0] = 9, [bm.pos] = 3, ['/old'] = 1 }
    s.ui.annotation.updateAnnotations = function(self, update, sort)
        if update then
            for _, item in ipairs(self.annotations) do item.pageno = pages[item.page] end
        end
        if sort then table.sort(self.annotations, function(a, b) return a.pageno < b.pageno end) end
    end
    s.ui.bookmark = { setDogearVisibility = function() dogear = copy(s.ui.annotation.annotations) end }
    local counts, calls = {}, 0
    s.ui.statistics = { data = counts, isEnabled = function() return true end }
    s.ui.annotation.getNumberOfHighlightsAndNotes = function(self)
        calls = calls + 1
        assert(self == s.ui.annotation and self.annotations[1].pageno == 3 and #disk[path].annotations == 2)
        return 1, 0
    end
    s.httpRequest = snapshot
    ds.fail = 'false'
    assert(not s:syncCurrentDocument())
    assert(not dogear and s.ui.annotation.annotations[1].page == '/old' and calls == 0)
    ds.fail = nil
    assert(s:syncCurrentDocument())
    assert(dogear and dogear[1].pageno == 3 and dogear[2].pageno == 9, 'dogear saw stale pages or order')
    assert(disk[path].annotations[2].page == ann.pos0 and not disk[path].annotations_externally_modified)
    assert(calls == 1 and counts.highlights == 1 and counts.notes == 0, 'live counts not refreshed')
    s.ui.statistics.isEnabled = function() return false end
    assert(s:syncCurrentDocument() and calls == 1)
end)

test('redownload restores instead of deleting; subsequent intentional removals sync', function()
    local s = reader()
    s.httpRequest = snapshot
    assert(s:syncCurrentDocument())
    disk[path] = {}
    s = reader(true)
    local posted
    s.httpRequest = function(_, _, _, p) posted = p; return snapshot() end
    s:seedDownloadedBookState(path, { partial_md5 = hash, latest_revision = 7 })
    noDeletes(posted)
    assert(#disk[path].annotations == 2)
    assert(disk[path].annotations_externally_modified == true, 'KOReader will skip reindex on open')
    disk[path].annotations_externally_modified = nil
    s.httpRequest = function() return 200, { matched = true } end
    assert(s:syncClosedBookAnnotations(path, hash))
    assert(not disk[path].annotations_externally_modified, 'unchanged sidecar flagged')
    disk[path].annotations = {}
    s = reader()
    s.httpRequest = function(_, _, _, p)
        assert(p.known_annotation_keys[1] == 'ann' and p.known_bookmark_keys[1] == 'bm')
        assert(#(p.annotations or {}) == 0 and #(p.bookmarks or {}) == 0)
        return 200, { matched = true }
    end
    assert(s:syncCurrentDocument())
end)

for _, mode in ipairs({'false', 'throw', 'nil'}) do
    test('open and closed sidecar failure: '..mode, function()
        local s, ds = reader()
        ds.fail = mode
        s.httpRequest = snapshot
        assert(not s:syncCurrentDocument(), 'open reported success')
        assert(#s.ui.annotation.annotations == 0, 'mutated live UI')
        assert(not s:syncClosedBookAnnotations(path, hash, ds), 'closed reported success')
        assert(not ds:readSetting('annotations_externally_modified'))
        ds.fail = nil
        s.httpRequest = function(_, _, _, p) noDeletes(p); return snapshot() end
        assert(s:syncCurrentDocument())
        assert(#disk[path].annotations == 2)
    end)
end

local function turn(file)
    local s, ds = reader(false, file)
    s:onReaderReady()
    ds:saveSetting('last_xpointer', '/body/6')
    ds:saveSetting('percent_finished', 0.6)
    s:onPageUpdate(6)
    ds:flush()
    s:onCloseDocument()
    now = now + 100
end

test('offline restart guards live pull and retries original turn on legacy PUT', function()
    turn()
    local s = reader()
    s:onReaderReady()
    local pushed
    s.httpRequest = function(_, method, _, p)
        if method == 'GET' then return 200, { timestamp = now-101, progress = '/body/3', percentage = 0.3 } end
        pushed = p
        return 200, { timestamp = now }
    end
    assert(s:pullCurrentProgress())
    assert(s:getCurrentProgress() == '/body/6', 'stale pull won')
    assert(s:pushCurrentProgress({ auto = true }))
    assert(pushed and pushed.timestamp == now-100 and pushed.progress == '/body/6')
    s = reader()
    s:onReaderReady()
    assert(s:pushCurrentProgress({ auto = true })) -- no HTTP after acceptance
end)

test('retry sends the pending position, not an older sidecar with its timestamp', function()
    turn()
    disk[path] = { last_xpointer = '/body/1', percent_finished = 0.1 }
    local s = reader()
    s:onReaderReady()
    local pushed
    s.httpRequest = function(_, _, _, p) pushed = p; return 200, { accepted = true, timestamp = now } end
    assert(s:pushCurrentProgress({ auto = true }))
    assert(pushed.progress == '/body/6' and pushed.percentage == 0.6 and pushed.timestamp == now-100)
end)

test('sweep retries unchanged revision and progress after failed seed and flush', function()
    local s = reader(true)
    local remote = { document = hash, partial_md5 = hash, progress = '/body/7',
        percentage = 0.7, timestamp = now, latest_revision = 42 }
    local requests = 0
    s.httpRequest = function(_, _, url, payload)
        if url:match('/batch$') then return 200, { books = { remote } } end
        noDeletes(payload)
        requests = requests + 1
        return snapshot()
    end
    fail_sidecar = 'throw'
    s:seedDownloadedBookState(path, remote)
    fail_sidecar = 'false'
    local ok, r = s:syncInProgressBooks()
    assert(ok and r.updated_progress == 0 and r.updated_annotations == 0 and requests == 2)
    assert(s:getProgressTimestamp(hash) == 0 and not disk[path].annotations)
    fail_sidecar = nil
    ok, r = s:syncInProgressBooks()
    assert(ok and r.updated_progress == 1 and r.updated_annotations == 1 and requests == 3)
    assert(disk[path].last_xpointer == '/body/7' and #disk[path].annotations == 2)
    assert(s:syncInProgressBooks())
    assert(requests == 3, 'revision not recorded after retry')
end)

test('offline restart guards closed sweep and seed', function()
    turn()
    local s = reader(true)
    local remote = { document = hash, partial_md5 = hash, timestamp = now-100, progress = '/body/4', percentage = 0.4 }
    s.httpRequest = function() return 200, { books = { remote } } end
    assert(s:syncInProgressBooks())
    assert(disk[path].last_xpointer == '/body/6', 'stale sweep won')
    s:seedDownloadedBookState(path, remote)
    assert(disk[path].last_xpointer == '/body/6', 'stale seed won')
    remote.timestamp = now
    assert(s:syncInProgressBooks())
    assert(disk[path].last_xpointer == '/body/4')
end)

test('rejected PUT reconciles by GET, retaining pending state if GET fails', function()
    turn()
    local s = reader()
    s:onReaderReady()
    local calls = ''
    s.httpRequest = function(_, method)
        calls = calls .. method
        if method == 'PUT' then return 200, { timestamp = now, accepted = false } end
        if calls == 'PUTGET' then return 503 end
        return 200, { timestamp = now, progress = '/body/8', percentage = 0.8 }
    end
    assert(not s:pushCurrentProgress({ auto = true }), 'rejection acknowledged')
    assert(calls == 'PUTGET' and s:getProgressTimestamp(hash) < now)
    s:pushCurrentProgress({ auto = true })
    assert(calls == 'PUTGETPUTGET' and s:getCurrentProgress() == '/body/8')
    assert(s:pushCurrentProgress({ auto = true }))
    assert(calls == 'PUTGETPUTGET')
end)

test('failed open progress flush does not acknowledge a jump', function()
    turn()
    local s, ds = reader()
    s:onReaderReady()
    ds.fail = 'throw'
    s.httpRequest = function() return 200, { timestamp = now, progress = '/body/9', percentage = 0.9 } end
    assert(not s:pullCurrentProgress({ quiet = true }))
    assert(s:getProgressTimestamp(hash) == now-100)
    ds.fail = nil
    assert(s:pullCurrentProgress({ quiet = true }))
    assert(disk[path].last_xpointer == '/body/9' and s:getProgressTimestamp(hash) == now)
end)

test('legacy UTF-8 echoes preserve tails; full-length edits and clears still merge', function()
    local text, note, title = ('x'):rep(4095), ('n'):rep(4999), ('b'):rep(499)
    local s = reader()
    s.httpRequest = snapshot
    assert(s:syncCurrentDocument())
    local list = s.ui.annotation.annotations
    list[1].text, list[1].note, list[2].note = text..'文', note..'文', title..'文'
    s.httpRequest = function()
        local a = copy(ann)
        a.text, a.note = text, note
        return 200, { matched = true, annotations = { upsert = { a } },
            bookmarks = { upsert = { { key = 'bm', pos = bm.pos, note = title } } } }
    end
    assert(s:syncCurrentDocument())
    local saved = disk[path].annotations
    assert(saved[1].text == text..'文' and saved[1].note == note..'文' and saved[2].note == title..'文')
    s.httpRequest = function(_, _, _, p)
        assert(p.annotations[1].text == text..'文' and p.annotations[1].note == note..'文')
        assert(p.bookmarks[1].note == title..'文')
        local a, b = copy(ann), copy(bm)
        a.text, a.note, b.note = text..'字', note..'字', title..'字'
        return 200, { matched = true, annotations = { upsert = { a } }, bookmarks = { upsert = { b } } }
    end
    assert(s:syncCurrentDocument())
    saved = disk[path].annotations
    assert(#saved == 2 and saved[1].text == text..'字' and saved[1].note == note..'字' and saved[2].note == title..'字')
    s.httpRequest = snapshot
    assert(s:syncCurrentDocument())
    assert(disk[path].annotations[1].text == ann.text and not disk[path].annotations[1].note)
end)

for k, value in pairs({ username = 'bob', server_url = 'https://two' }) do
    test('isolate '..k..' changes including statistics history', function()
        turn()
        local s = reader()
        s.httpRequest = snapshot
        assert(s:syncCurrentDocument())
        rows = { { hash, now-200, 40 } }
        assert(#s:readUnsentSessions() == 1)
        disk['/settings/spine_sync.lua'][k] = value
        s = reader()
        s:onReaderReady()
        assert(s:getProgressTimestamp(hash) == 0)
        s.httpRequest = function(_, method, _, p)
            assert(method ~= 'PUT', 'foreign progress uploaded')
            noDeletes(p)
            assert(#(p.annotations or {}) + #(p.bookmarks or {}) == 0, 'foreign annotations uploaded')
            return 200, { matched = true }
        end
        s:syncCurrentDocument()
        s:pushCurrentProgress()
        assert(#s:readUnsentSessions() == 0, 'foreign sessions replayed')
    end)
end

test('short sessions wait for more reading; growth reuses the acknowledged ID', function()
    local start, uploads = now-100, {}
    local function upload()
        local s = reader(true)
        s.httpRequest = function(_, method, url, p)
            assert(method == 'PUT' and url:match('/stats/sessions$') and #p.items == 1)
            local item = p.items[1]
            uploads[#uploads+1] = item
            return 200, { accepted_session_ids = { item.session_id } }
        end
        assert(s:pushReadingSessions())
    end
    rows = { { hash, start, 6 } }
    upload()
    assert(#uploads == 0, 'premature upload of a short session')
    rows[2] = { hash, start+10, 4 }
    upload()
    assert(#uploads == 1 and uploads[1].started_at == start and uploads[1].seconds == 10)
    upload()
    assert(#uploads == 1, 'unchanged checkpoint replayed')
    rows[2][3] = 12
    upload()
    assert(#uploads == 2 and uploads[2].seconds == 18 and uploads[1].session_id == uploads[2].session_id)
end)

test('overlapping page timers count only active time and never exceed elapsed time', function()
    rows = { { hash, now-100, 18 }, { hash, now-95, 15 }, { hash, now-75, 10 } }
    local s = reader(true)
    local item = s:readUnsentSessions()[1]
    assert(item.seconds == 30 and item.ended_at - item.started_at == 35, 'overlapping timers counted twice')
end)

test('session payload has a stable device, safe distinct IDs and only specific acknowledgements stick', function()
    disk[config_path].device_id = '  '
    rows = { { hash, now-30, 10 }, { other, now-30, 20 } }
    local s, id, device = reader(true)
    s.httpRequest = function(_, _, _, p)
        device = p.device_id
        assert(device:match('%S'), 'empty device')
        local first = p.items[1].session_id
        id = p.items[2].session_id
        assert(first ~= id and #id <= 64 and id:match('^[A-Za-z0-9_-]+$'), 'invalid or colliding IDs')
        return 200, { accepted_session_ids = { first, first, 'unrelated' } }
    end
    local ok, count = s:pushReadingSessions()
    assert(ok and count == 1)
    s = reader(true)
    local unsent = s:readUnsentSessions()
    assert(s:getDeviceID() == device and #unsent == 1 and unsent[1].session_id == id)
end)

test('missing device identity prevents upload without acknowledging reading', function()
    rows = { { hash, now-30, 15 } }
    local s = reader(true)
    s.getDeviceID = function() return '' end
    assert(not s:pushReadingSessions()) -- unexpected HTTP fails the test
    assert(#reader(true):readUnsentSessions() == 1)
end)

test('sessions split at the seven-day protocol limit without discarding the tail', function()
    local week = 7*86400
    rows = { { hash, now-week-20, week }, { hash, now-20, 20 } }
    local items = reader(true):readUnsentSessions()
    assert(#items == 2 and items[1].seconds == week and items[2].seconds == 20)
end)

local function action(s, text)
    for _, item in ipairs(s:buildMenuItems()) do
        if item.text == text then return item.callback() end
    end
    error('missing menu action: '..text)
end
local function drain()
    for i = 1, 1000 do
        if not tasks[1] then return end
        table.remove(tasks, 1)()
    end
    error('scheduled work never finished')
end
local function online(closed)
    local s = reader(closed)
    s.isOnline = function() return true end
    return s
end

local function wifiReader()
    device.hasSeamlessWifiToggle = function() return true end
    device.isAndroid = function() return false end
    local calls = { checks = 0, dns = 0, prompts = 0, pushes = 0, pulls = 0, enables = 0, disables = 0 }
    net.isConnected = function() calls.checks = calls.checks+1; return calls.connected == true end
    net.isWifiOn = function() return calls.on == true end
    net.isOnline = function() calls.dns = calls.dns+1; return false end
    net.runWhenConnected = function(_, cb) calls.prompts = calls.prompts+1; calls.manual = cb end
    net.enableWifi = function(_, cb, interactive)
        calls.enables = calls.enables+1
        calls.callback, calls.interactive = cb, interactive
        if calls.immediate then calls.connected, calls.on = true, true; cb() end
        return calls.accepted
    end
    net.disableWifi = function(_, cb, interactive)
        calls.disables = calls.disables+1
        calls.silent = cb == nil and interactive == false
    end
    local s = reader(true)
    s.isOnline = nil -- use the plugin's real connectivity check
    s.settings:saveSetting('auto_sync_shelf', false)
    s.isPassiveUpdateCheckDue = function() return false end
    s.pushActiveAndSessions = function() calls.pushes = calls.pushes+1 end
    s.pullActiveAndSweep = function() calls.pulls = calls.pulls+1 end
    return s, calls
end

test('LAN sync requires no Internet probe and legacy manual callbacks expire on account switch', function()
    local s, c = wifiReader()
    local requests = 0
    s.httpRequest = function() requests = requests+1; return 200, {authorized='OK'} end
    c.connected = true
    s:testConnection(); s:onSuspend()
    assert(requests == 1 and c.pushes == 1 and c.dns == 0 and c.enables+c.disables == 0)
    s:onResume(); drain()
    c.connected = false
    s:testConnection()
    assert(c.manual and c.dns == 0)
    c.connected = true
    c.manual(); c.manual()
    assert(requests == 2)
    net.isConnected, net.runWhenConnected = nil, nil
    local legacy
    net.runWhenOnline = function(_, cb) legacy = cb end
    s:testConnection()
    assert(legacy and c.dns > 0)
    s.settings:saveSetting('username', 'bob'); s:activateAccount()
    net.isOnline = function() return true end
    legacy()
    assert(requests == 2, 'old request ran under a new account')
end)

test('offline resume waits passively for association, coalesces network events and stops retrying', function()
    local s, c = wifiReader()
    s:onResume()
    assert(tasks[1] and c.pulls == 0, 'offline resume discarded')
    table.remove(tasks, 1)()
    c.connected = true
    drain()
    assert(c.pulls == 1, 'missed late association without a network event')
    s:onResume(); s:onNetworkConnected(); drain()
    assert(c.pulls == 2)
    c.connected, c.checks = false, 0
    s:onResume(); drain()
    assert(c.checks > 0 and c.checks <= 8 and c.pulls == 2)
    s:onResume()
    local stale = assert(tasks[1])
    s:onSuspend()
    c.connected = true
    stale(); drain()
    assert(c.pulls == 2, 'cancelled wake task survived suspend')
    assert(c.dns+c.prompts+c.enables+c.disables == 0 and not shown)
end)

test('sleep Wi-Fi option requires a non-Android seamless device, explicit opt-in and an idle off radio', function()
    local s, c = wifiReader()
    local label = 'Enable Wi-Fi to sync before sleep'
    s:onSuspend()
    assert(c.enables == 0)
    action(s, label)
    for _, reason in ipairs({'android', 'unsupported', 'on', 'pending_connection', 'pending_connectivity_check'}) do
        device.isAndroid = function() return reason == 'android' end
        device.hasSeamlessWifiToggle = function() return reason ~= 'unsupported' end
        if reason == 'android' or reason == 'unsupported' then
            for _, item in ipairs(s:buildMenuItems()) do assert(item.text ~= label, reason) end
        end
        c.on, net[reason] = reason == 'on', true
        s:onSuspend()
        net[reason] = nil
        assert(c.enables+c.disables+c.pushes == 0, reason)
    end
end)

for _, mode in ipairs({'async', 'sync', 'busy', 'failure', 'sync failure'}) do
    test('suspend waits for both acceptance and connection: '..mode, function()
        disk[config_path].enable_wifi_on_sleep = true
        local s, c = wifiReader()
        c.immediate = mode == 'sync' or mode == 'sync failure'
        if mode ~= 'busy' then c.accepted = mode == 'async' or mode == 'sync' end
        s:onSuspend()
        assert(c.enables == 1 and c.callback and c.interactive == false and c.checks <= 2)
        if not c.immediate then assert(c.pushes+c.disables == 0) end
        c.on, c.connected = true, true
        s:onNetworkConnected(); c.callback(); c.callback(); s:onNetworkConnected(); drain()
        local count = c.accepted and 1 or 0
        assert(c.pushes == count and c.disables == count and (count == 0 or c.silent))
        assert(c.pulls == 0 and c.dns == 0)
    end)
end

for _, cancel in ipairs({'onResume', 'onCloseDocument', 'onSuspend', 'account'}) do
    test('stale Wi-Fi callbacks cannot sync or disable after '..cancel, function()
        disk[config_path].enable_wifi_on_sleep = true
        local s, c = wifiReader()
        c.accepted = true
        s:testConnection()
        s:onSuspend()
        local late = assert(c.callback)
        if cancel == 'account' then
            s.settings:saveSetting('username', 'bob'); s:activateAccount()
        else
            s[cancel](s)
        end
        c.connected, c.on = true, true
        local requests = 0
        s.httpRequest = function() requests = requests+1; return 200 end
        late(); c.manual()
        assert(requests+c.pushes+c.disables == 0)
    end)
end

local function receipt(p)
    local status = p.summary and p.summary.status
    return 200, { document = p.document, accepted = #p.pages, finished = status == 'complete', on_hold = status == 'abandoned' }
end
local full, notes = 'Upload full reading history', 'Upload saved highlights and bookmarks'
local finished = { status = 'complete', modified = '2020-02-29' }

local function sweepRequests(s, revision, reply)
    local posts = {}
    s.httpRequest = function(_, _, url, p)
        if url:match('/batch$') then
            return 200, { books = { [hash] = { latest_revision = revision, timestamp = now,
                progress = '/remote', percentage = .9 } } }
        end
        assert(url:match('/sync/'..hash..'$'), url)
        posts[#posts+1] = p
        return 200, reply or { matched = true }
    end
    return posts
end

test('closed edits retry failed persistence, refresh native counts and settle at unchanged revision', function()
    disk[path].doc_props = { title = 'Title', authors = 'Author' }
    disk[path].partial_md5_checksum = hash
    local s = reader(true)
    local _, reply = snapshot()
    local posts = sweepRequests(s, 7, reply)
    local module = 'apps/reader/modules/readerannotation'
    local updates, counts = {}, 0
    mods[module] = { getNumberOfHighlightsAndNotes = function(self, list)
        counts = counts + 1
        assert(self == mods[module] and #disk[path].annotations == #list)
        if #list == 2 then return 1, 1 end
        return 0, 0
    end }
    s.ui = { bookinfo = { extendProps = function(props, file)
        assert(file == path and props.title == 'Title')
        props.title = 'Extended'
    end }, statistics = { updateBookAnnotationsNumber = function(_, props, digest, h, n)
        updates[#updates+1] = { props = props, digest = digest, h = h, n = n }
    end } }
    assert(s:syncInProgressBooks())
    local list = disk[path].annotations
    list[1], list[2] = list[2], list[1]
    list[1].display_only = 'ignored'
    assert(s:syncInProgressBooks() and #posts == 1, 'replayed remote merge or local reorder')
    list[2].color = 'blue'
    reply.annotations, reply.bookmarks = { delete = { 'ann' } }, nil
    fail_sidecar = 'false'
    assert(s:syncInProgressBooks() and #posts == 2, 'missed metadata-only edit')
    assert(#disk[path].annotations == 2 and counts == 1 and #updates == 1 and updates[1].n == 1)
    fail_sidecar = nil
    assert(s:syncInProgressBooks() and #posts == 3 and posts[3].annotations[1].color == 'blue')
    assert(#disk[path].annotations == 1 and #updates == 2 and updates[2].h == 0 and updates[2].n == 0)
    assert(updates[2].digest == hash and updates[2].props.title == 'Extended' and disk[path].doc_props.title == 'Title')
    assert(s:syncInProgressBooks() and #posts == 3)
    disk[path].annotations = {}
    assert(s:syncInProgressBooks() and #posts == 4 and posts[4].known_bookmark_keys[1] == 'bm')
    assert(not posts[4].bookmarks and #updates == 2)
    assert(s:syncInProgressBooks() and #posts == 4)
    mods[module] = nil
end)

test('legacy key baseline reconciles once; failed or unrelated receipts cannot acknowledge local notes', function()
    local s = reader(true)
    disk[path].spine_sync = { scope = s.scope, document = hash, revision = 4,
        bookmark_keys = { 'bm' }, annotation_keys = {} }
    disk[path].annotations = { { _spine_key = 'bm', page = bm.pos, note = 'offline' } }
    local reply = { matched = true, document = other }
    local posts = sweepRequests(s, 4, reply)
    assert(s:syncInProgressBooks() and #posts == 1, 'missed pre-upgrade note')
    reply.document, reply.matched = hash, false
    assert(s:syncInProgressBooks() and #posts == 2)
    reply.matched = true
    assert(s:syncInProgressBooks() and #posts == 3 and posts[3].bookmarks[1].note == 'offline')
    assert(s:syncInProgressBooks() and #posts == 3)
    disk[path].annotations[1].datetime_updated = '2026-02-01 01:02:03'
    assert(s:syncInProgressBooks() and #posts == 4, 'missed timestamp-only edit')
    disk[path].annotations[1].note = 'changed'
    assert(s:syncInProgressBooks() and #posts == 5, 'missed same-key edit')
end)

test('absent or damaged annotations cannot delete; replacement, checksum and ownership block uploads', function()
    local s = reader(true)
    s.httpRequest = snapshot
    assert(s:syncClosedBookAnnotations(path, hash))
    local original = copy(disk[path])
    local attempted = sweepRequests(s, 10)
    mods.docsettings.open = function() return { readSetting = function() error('cannot read sidecar') end } end
    local ok, result = pcall(s.syncInProgressBooks, s)
    mods.docsettings.open = open
    assert(ok and result and #attempted == 0, 'unreadable sidecar interrupted sweep')
    for _, bad in ipairs({ false, 'broken', { {} }, { [2] = { page = bm.pos } } }) do
        disk[path] = copy(original)
        disk[path].annotations = bad or nil
        local posts = sweepRequests(s, 10)
        assert(s:syncInProgressBooks())
        for _, p in ipairs(posts) do noDeletes(p) end
    end
    for _, bad in ipairs({ 'checksum', 'account', 'document', 'replacement' }) do
        disk[path] = copy(original)
        disk[path].annotations = {}
        if bad == 'checksum' then disk[path].partial_md5_checksum = other
        elseif bad == 'account' then disk[path].spine_sync.scope = 'bob'
        elseif bad == 'document' then disk[path].spine_sync.document = other
        else files[path].digest = other end -- same size/mtime as cached file
        local posts = sweepRequests(s, 10)
        assert(s:syncInProgressBooks() and #posts == 0, bad)
    end
end)

for _, status in ipairs({ 'complete', 'abandoned' }) do
    test('resume exchanges offline annotations once without moving '..status..' books', function()
        disk[path].summary = { status = status, modified = finished.modified }
        disk[path].annotations = { { page = bm.pos, note = 'new' } }
        local s = online(true)
        local posts = sweepRequests(s, 0)
        s:onResume(); drain()
        assert(#posts == 1 and posts[1].bookmarks[1].note == 'new')
        noDeletes(posts[1])
        now = now + 60
        s:onResume(); drain()
        assert(#posts == 1 and disk[path].last_xpointer == '/body/1' and disk[path].percent_finished == .1)
        assert(disk[path].summary.status == status and disk[path].summary.modified == finished.modified)
    end)
end

test('wake caps annotation requests and rotates past failures across restarts', function()
    local books, seen = {}, {}
    for i = 1, 5 do
        local file, digest = '/books/'..i..'.epub', ('%032x'):format(i)
        history[i] = { file = file }
        files[file] = { digest = digest, size = 100 }
        disk[file] = { annotations = { { page = '/saved' } } }
        books[digest] = { latest_revision = 1 }
    end
    for i = 1, 3 do
        local s, posts = online(true), 0
        s.httpRequest = function(_, _, url)
            if url:match('/batch$') then return 200, { books = books } end
            seen[url:match('/sync/(%x+)$')] = true
            posts = posts + 1
            return 503
        end
        s:onResume(); drain()
        assert(posts <= 2, 'wake attempted too many full exchanges')
    end
    for digest in pairs(books) do assert(seen[digest], 'starved a later book') end
end)

test('rolling cutoff never issues a second ID for the tail of a checkpoint', function()
    local t = now-90*86400
    rows = { { hash, t-50, 20 }, { hash, t+20, 40 }, { hash, t+370, 10 } }
    local items = reader(true):readUnsentSessions()
    assert(#items == 1 and items[1].started_at == t+370, 'orphan tail uploaded')
end)

test('confirmed history streams complete checkpoints, page chunks, stats-only and Finished books', function()
    disk[path].summary = finished
    local t = now-400*86400
    for i = 1, 503 do rows[i] = { hash:upper(), t+i, 1, i, 600 } end
    rows[504] = { other, now-100, 30, 0, 0 }
    local s, pages, sessions, summaries = online(true), {}, {}, 0
    s.httpRequest = function(_, method, url, p)
        assert(p.device_id == 'reader')
        if method == 'PUT' and url:match('/stats/sessions$') then
            local ids = {}
            for _, item in ipairs(p.items) do
                table.insert(sessions, item); table.insert(ids, item.session_id)
            end
            return 200, { accepted_session_ids = ids }
        end
        assert(method == 'POST' and url:match('/api/v1/stats/koreader/pages$'))
        assert(#p.pages <= 500 and (#p.pages > 0 or p.summary))
        if p.summary then
            assert(#sessions == 2 and pages[t+503] and pages[now-100], 'Finished sent before all timers')
            assert(p.document == hash and p.summary.modified == finished.modified and type(p.summary.utc_offset_minutes) == 'number')
            summaries = summaries + 1
        end
        for _, row in ipairs(p.pages) do
            assert(row.utc_offset_minutes and not pages[row.start_time])
            pages[row.start_time] = p.document
        end
        return receipt(p)
    end
    action(s, full)
    assert(not next(pages) and #sessions == 0 and shown.ok_callback, 'missing confirmation')
    shown.ok_callback(); drain()
    assert(summaries == 1 and pages[t+1] == hash and pages[t+503] == hash and pages[now-100] == other)
    assert(#sessions == 2 and sessions[1].seconds == 503 and sessions[1].session_id == 'ko-aaaaaaaaaaaa-'..(t+1))
    assert(sessions[2].session_id == 'ko-bbbbbbbbbbbb-'..(now-100))
end)

test('failed timer upload defers Finished; missing statistics still permits a summary', function()
    disk[path].summary = finished
    rows = { {hash, now-60, 5} }
    local s, timers, summaries = online(true), 0, 0
    s.httpRequest = function(_, _, _, p)
        if p.summary then summaries = summaries+1; return receipt(p) end
        timers = timers+1
        return 503
    end
    action(s, full); shown.ok_callback(); drain()
    assert(timers == 1 and summaries == 0 and shown.text:find('503'))
    rows = nil
    action(s, full); shown.ok_callback(); drain()
    assert(summaries == 1 and shown.text:find('Errors: 0'))
end)

local second_path = '/books/Other.epub'
local function addBook()
    files[second_path] = { digest = other, size = 50 }
    disk[second_path] = { summary = copy(finished), annotations = { { page = '/second' } } }
    history[#history+1] = { file = second_path }
end

local function progressRequests(s, reply)
    local trace = { methods = '', puts = {} }
    s.httpRequest = function(_, method, url, p)
        if url:match('/batch$') then return 200, { books = {} } end
        if not url:match('/syncs/progress') then return snapshot() end
        trace.methods = trace.methods .. method
        if method == 'PUT' then table.insert(trace.puts, p) end
        return reply(method, p)
    end
    return trace
end

for _, hook in ipairs({'onReaderReady', 'onNetworkConnected', 'onResume'}) do
    test(hook..' retries only the latest offline turn before pulling', function()
        turn()
        local s, ds = reader()
        if hook ~= 'onReaderReady' then
            s:onReaderReady()
            ds:saveSetting('last_xpointer', '/body/7')
            ds:saveSetting('percent_finished', .7)
            s:onPageUpdate(7)
            now = now + 20
        end
        local calls = progressRequests(s, function(method, p)
            if method == 'PUT' then return 200, {accepted=true, timestamp=p.timestamp} end
            return 200, {timestamp=now-121, progress='/body/3', percentage=.3}
        end)
        s.isOnline = function() return true end
        s[hook](s); drain()
        local p = calls.puts[1]
        assert(calls.methods == 'PUTGET', calls.methods)
        local reopened = hook == 'onReaderReady'
        assert(p.timestamp == now-(reopened and 100 or 20) and p.progress == (reopened and '/body/6' or '/body/7'))
        assert(s:getCurrentProgress() == p.progress and not reader(true):getProgressState(hash).dirty)
        local again = online()
        local next_calls = progressRequests(again, function() return 200, {} end)
        again:onReaderReady(); again:onCloseDocument()
        assert(next_calls.methods == 'GET', 'uploaded without another turn')
    end)
end

test('failed live retry survives restart; rejection fetches the winner once', function()
    local s, ds = reader()
    s:onReaderReady()
    ds:saveSetting('last_xpointer', '/body/5')
    ds:saveSetting('percent_finished', .5)
    s:onPageUpdate(5)
    s.isOnline = function() return true end
    local failed = progressRequests(s, function() return nil, nil, 'timeout' end)
    s:onResume(); drain()
    assert(failed.methods == 'PUT' and reader(true):getProgressState(hash).pending.progress == '/body/5')
    now = now + 60
    s = online()
    local calls = progressRequests(s, function(method)
        if method == 'PUT' then return 200, {accepted=false, timestamp=now} end
        return 200, {timestamp=now, progress='/body/8', percentage=.8}
    end)
    s:onReaderReady()
    assert(calls.methods == 'PUTGET' and calls.puts[1].timestamp == now-60)
    assert(disk[path].last_xpointer == '/body/8' and not reader(true):getProgressState(hash).dirty)
end)

test('a legacy retry receipt cannot assign a newer winner timestamp to a stale turn', function()
    turn()
    local s = online()
    local calls = progressRequests(s, function(method)
        if method == 'PUT' then return 200, {timestamp=now} end
        return 200, {timestamp=now, progress='/body/8', percentage=.8}
    end)
    s:onReaderReady()
    assert(calls.methods == 'PUTGET' and disk[path].last_xpointer == '/body/8')
end)

test('suspend reconciles a rejected zero turn only at or beyond the receipt', function()
    local s, ds = reader()
    s:onReaderReady()
    ds:saveSetting('last_xpointer', '/body/0')
    ds:saveSetting('percent_finished', 0)
    s:onPageUpdate(1)
    local stale = true
    local calls = progressRequests(s, function(method)
        if method == 'PUT' then return 200, {accepted=false, timestamp=now-10} end
        if stale then return 200, {timestamp=now-11, progress='/body/3', percentage=.3} end
        return 200, {timestamp=now-10, progress='/body/8', percentage=.8}
    end)
    s.isOnline = function() return true end
    s:onSuspend()
    assert(calls.methods == 'PUTGET' and reader(true):getProgressState(hash).pending.progress == '/body/0')
    stale = false
    s:onResume(); drain()
    assert(s:getCurrentProgress() == '/body/8' and disk[path].last_xpointer == '/body/8')
    s:onPageUpdate(8); s:onSuspend()
    assert(calls.methods == 'PUTGETPUTGET' and reader(true):getProgressTimestamp(hash) == now-10)
end)

test('closed retry honors an equal-time rejection and does not repeat it', function()
    turn()
    local s = online(true)
    local calls = progressRequests(s, function(method)
        if method == 'PUT' then return 200, {accepted=false, timestamp=now-100} end
        return 200, {timestamp=now-100, progress='/body/8', percentage=.8}
    end)
    fail_sidecar = 'false'
    s:onResume(); drain()
    assert(calls.methods == 'PUTGET' and reader(true):getProgressState(hash).dirty)
    fail_sidecar = nil
    now = now + 100
    s:onResume(); drain()
    assert(disk[path].last_xpointer == '/body/8' and not reader(true):getProgressState(hash).dirty)
    now = now + 100
    s:onResume(); drain()
    assert(calls.methods == 'PUTGET', calls.methods)
end)

test('a delayed rejection prompt cannot replace a new offline turn', function()
    turn()
    disk[config_path].auto_apply_progress = false
    local s = online()
    local calls = progressRequests(s, function(method)
        if method == 'PUT' then return 200, {accepted=false, timestamp=now-101} end
        return 200, {timestamp=now-101, progress='/body/8', percentage=.8}
    end)
    s:onReaderReady()
    assert(shown and shown.ok_callback and s:getCurrentProgress() == '/body/6')
    local accept = shown.ok_callback
    s.isOnline = function() return false end
    s.ui.doc_settings:saveSetting('last_xpointer', '/body/7')
    s:onPageUpdate(7); accept(); s:onCloseDocument()
    assert(calls.methods == 'PUTGET' and reader(true):getProgressState(hash).pending.progress == '/body/7')
end)

test('closed winner waits for confirmation and a newer offer survives an offline reopen', function()
    turn()
    disk[config_path].auto_apply_progress = false
    local manager = online(true)
    local retry = progressRequests(manager, function(method)
        if method == 'PUT' then return 200, {accepted=false, timestamp=now-101} end
        return 200, {timestamp=now-101, progress='/body/8', percentage=.8}
    end)
    manager:onResume(); drain()
    assert(retry.methods == 'PUTGET' and disk[path].last_xpointer == '/body/6')
    local s = online()
    local calls = progressRequests(s, function()
        return 200, {timestamp=now, progress='/body/9', percentage=.9}
    end)
    s:onReaderReady()
    assert(shown and shown.ok_callback and s:getCurrentProgress() == '/body/6')
    s:onCloseDocument()
    assert(calls.methods == 'GET', calls.methods)
    shown = nil
    s = reader()
    s:onReaderReady()
    assert(shown and shown.ok_callback and s:getCurrentProgress() == '/body/6')
    shown.ok_callback()
    assert(disk[path].last_xpointer == '/body/9' and not reader(true):getProgressState(hash).dirty)
end)

for _, hook in ipairs({'suspend', 'periodic', 'close'}) do
    test(hook..' verifies a legacy receipt after a failed reconnect PUT', function()
        disk[config_path].periodic_sync_pages = 1
        local s, ds = reader()
        s:onReaderReady()
        s.isOnline = function() return true end
        s:onNetworkConnected()
        ds:saveSetting('last_xpointer', '/body/5')
        ds:saveSetting('percent_finished', .5)
        s:onPageUpdate(5)
        local failed = progressRequests(s, function() return 503 end)
        table.remove(tasks, 1)() -- reconnect before the idle push
        assert(failed.methods == 'PUT')
        local turn_ts = now
        if hook ~= 'close' then now = now + 60 end -- close can tie the turn's timestamp
        local calls = progressRequests(s, function(method)
            if method == 'PUT' then return 200, {timestamp=now} end
            return 200, {timestamp=now, progress='/body/8', percentage=.8}
        end)
        if hook == 'suspend' then s:onSuspend()
        elseif hook == 'close' then s:onCloseDocument()
        else drain() end
        assert(calls.methods == 'PUTGET' and calls.puts[1].timestamp == turn_ts, calls.methods)
        assert(disk[path].last_xpointer == '/body/8' and not reader(true):getProgressState(hash).dirty)
        s:onPageUpdate(8); s:onCloseDocument()
        assert(#calls.puts == 1)
    end)
end

test('a stale GET newer than the turn is not proof of a legacy retry winner', function()
    turn()
    local s = online()
    local calls = progressRequests(s, function(method)
        if method == 'PUT' then return 200, {timestamp=now} end
        return 200, {timestamp=now-1, progress='/body/3', percentage=.3}
    end)
    s:onReaderReady()
    assert(calls.methods == 'PUTGET' and s:getCurrentProgress() == '/body/6')
    assert(reader(true):getProgressState(hash).pending.progress == '/body/6')
end)

test('file manager and another book rotate one pending closed retry even after a failure', function()
    local manager = online(true) -- survives the reader closing
    addBook()
    disk[second_path] = copy(disk[path])
    turn(); turn(second_path)
    history[1], history[2] = nil, nil
    local failed = progressRequests(manager, function() return 503 end)
    manager:onNetworkConnected(); drain()
    assert(failed.methods == 'PUT', failed.methods)
    local s = online(true)
    local next_calls = progressRequests(s, function(_, p) return 200, {accepted=true, timestamp=p.timestamp} end)
    s:onResume(); drain()
    assert(next_calls.methods == 'PUT' and next_calls.puts[1].document ~= failed.puts[1].document)
    local pending = failed.puts[1].document
    s = reader(false, pending == hash and second_path or path)
    s.isOnline = function() return true end
    local calls = progressRequests(s, function(method, p)
        if method == 'PUT' then return 200, {accepted=true, timestamp=p.timestamp} end
        return 200, {}
    end)
    s:onReaderReady()
    assert(calls.methods == 'PUTGET' and calls.puts[1].document == pending)
    assert(calls.puts[1].progress == '/body/6' and calls.puts[1].timestamp == now-(pending == hash and 200 or 100))
    assert(not reader(true):getProgressState(pending).dirty)
end)

test('closed retry requires matching file, sidecar, account and no explicit mark', function()
    turn()
    local original = copy(disk[path])
    local function retry()
        local s = online(true)
        local calls = progressRequests(s, function(method)
            if method == 'PUT' then return 200, {accepted=false, timestamp=now} end
            return 200, {timestamp=now, progress='/body/9', percentage=.9}
        end)
        s:onResume(); drain()
        return calls.methods
    end
    files[path].digest = other
    assert(retry() == '')
    files[path].digest = hash
    for _, bad in ipairs({{}, {partial_md5_checksum=other, spine_sync=original.spine_sync},
            {spine_sync={scope='bob', document=hash}}, {summary=finished, spine_sync=original.spine_sync},
            {summary={status='abandoned'}, spine_sync=original.spine_sync}}) do
        disk[path] = bad
        assert(retry() == '')
    end
    disk[path] = original
    disk[config_path].username = 'bob'
    assert(retry() == '')
    disk[config_path].username = 'alice'
    assert(retry() == 'PUTGET' and disk[path].last_xpointer == '/body/9')
    assert(not reader(true):getProgressState(hash).dirty)
end)

local function downloadPercent()
    disk[path] = nil
    local remote = {partial_md5=hash, percentage=.375, timestamp=100}
    reader(true):seedDownloadedBookState(path, remote)
    return remote
end

-- The reader opens at a locator, not the file manager's percent_finished.
local function rollingReader()
    local s, ds = reader()
    local events = {}
    local page = tonumber((ds:readSetting('last_xpointer') or ''):match('/(%d+)$')) or 1
    s.jumpToRemoteProgress = nil
    s.ui.document.getXPointer = function() return '/body/'..page end
    s.ui.document.getPageCount = function() return 200 end
    s.ui.getCurrentPage = function() return page end
    s.ui.handleEvent = function(_, e)
        events[#events+1] = e
        if e.name == 'GotoPercent' then page = e.value * 2; s:onPageUpdate(page) end
    end
    return s, events, ds
end

for _, choice in ipairs({'auto', 'sync', 'keep'}) do
    test('accepted retry restores a stale opening position: '..choice, function()
        turn()
        disk[path].last_xpointer, disk[path].percent_finished = '/body/1', .1
        disk[config_path].auto_apply_progress = choice == 'auto'
        local s, events = rollingReader()
        s.ui.document.getPageCount = function() return 10 end
        s.ui.handleEvent = function(_, e)
            events[#events+1] = e
            s.ui.document.getXPointer = function() return e.value end
            s.ui.getCurrentPage = function() return 6 end
            s:onPageUpdate(6)
        end
        s.isOnline = function() return true end
        local calls = progressRequests(s, function(method)
            if method == 'PUT' then return 200, {accepted=true, timestamp=now} end
            return 200, {timestamp=now, progress='/body/6', percentage=.6}
        end)
        s:onReaderReady()
        assert(calls.methods == 'PUTGET' and calls.puts[1].progress == '/body/6')
        if choice ~= 'auto' then
            assert(#events == 0 and shown and shown.ok_callback and disk[path].last_xpointer == '/body/1')
            if choice == 'sync' then shown.ok_callback() else shown.cancel_callback() end
        end
        local expected = choice == 'keep' and '/body/1' or '/body/6'
        assert(s:getCurrentProgress() == expected and disk[path].last_xpointer == expected)
        assert(#events == (choice == 'keep' and 0 or 1))
        s:onPageUpdate(); s:onSuspend(); s:onCloseDocument()
        assert(calls.methods == 'PUTGET' and not reader(true):getProgressState(hash).dirty)
    end)
end

for _, connected in ipairs({false, true}) do
    test('first open applies percentage seed once, online='..tostring(connected), function()
        local remote = downloadPercent()
        local s, events = rollingReader()
        s.isOnline = function() return connected end
        local calls = progressRequests(s, function() return 200, remote end)
        s:onReaderReady(); drain()
        assert(#events == 1 and events[1].name == 'GotoPercent' and events[1].value == 37.5)
        s:onCloseDocument()
        assert(calls.methods == (connected and 'GET' or ''))
        assert(disk[path].last_xpointer == '/body/75' and not disk[path].last_percent)
        s, events = rollingReader()
        s:onReaderReady()
        assert(#events == 0 and s:getProgressTimestamp(hash) == 100 and not s:getProgressState(hash).dirty)
    end)
end

test('a no-op event or failed sidecar write leaves the seed retryable', function()
    downloadPercent()
    local s = rollingReader()
    s.ui.handleEvent = noop
    s:onReaderReady()
    assert(reader(true):getProgressTimestamp(hash) == 0, 'acknowledged a no-op')
    fail_sidecar = 'false'
    s = rollingReader()
    s:onReaderReady()
    assert(s:getCurrentProgress() == '/body/75' and reader(true):getProgressTimestamp(hash) == 0)
    s:onPageUpdate(75); s:onSaveSettings()
    assert(not reader(true):getProgressState(hash).dirty, 'remote refresh became an upload')
    fail_sidecar = nil
    s = rollingReader()
    s:onReaderReady()
    assert(disk[path].last_xpointer == '/body/75' and reader(true):getProgressTimestamp(hash) == 100)
end)

for _, choice in ipairs({'sync', 'keep', 'turn'}) do
    test('percentage seed confirmation: '..choice, function()
        disk[config_path].auto_apply_progress = false
        local remote = downloadPercent()
        local s, events = rollingReader()
        s.isOnline = function() return true end
        progressRequests(s, function() return 200, remote end)
        s:onReaderReady()
        assert(shown and shown.ok_callback and #events == 0 and s:getProgressTimestamp(hash) == 0)
        if choice == 'turn' then
            s.ui.document.getXPointer = function() return '/body/3' end
            s:onPageUpdate(3)
        end
        if choice == 'keep' then shown.cancel_callback() else shown.ok_callback() end
        s:onSaveSettings()
        assert(#events == (choice == 'sync' and 1 or 0))
        local saved = reader(true):getProgressState(hash)
        if choice == 'turn' then assert(saved.pending.progress == '/body/3' and saved.timestamp == 0)
        else assert(saved.timestamp == 100 and disk[path].last_xpointer == (choice == 'sync' and '/body/75' or '/body/1')) end
    end)
end

test('equal timestamp restores an empty replacement without replaying an older seed', function()
    downloadPercent()
    rollingReader():onReaderReady()
    local remote = downloadPercent()
    remote.progress = '' -- GET serializes a missing locator as an empty string
    reader(true):seedDownloadedBookState(path, {partial_md5=hash, percentage=.9, timestamp=99})
    local s, events = rollingReader()
    s.isOnline = function() return true end
    progressRequests(s, function() return 200, remote end)
    s:onReaderReady()
    assert(#events == 1 and events[1].value == 37.5 and disk[path].last_xpointer == '/body/75')
end)

test('reconnect supersedes a stale offline confirmation', function()
    disk[config_path].auto_apply_progress = false
    downloadPercent()
    local s, events = rollingReader()
    s:onReaderReady()
    local stale = shown.ok_callback
    s.isOnline = function() return true end
    progressRequests(s, function() return 200, {timestamp=101, percentage=.6} end)
    s:onNetworkConnected(); drain()
    stale()
    assert(#events == 0 and s:getProgressTimestamp(hash) == 0)
    shown.ok_callback()
    assert(#events == 1 and events[1].value == 60 and s:getProgressTimestamp(hash) == 101)
end)

test('newer online position supersedes the seed without an intermediate jump', function()
    downloadPercent()
    local s, events = rollingReader()
    s.isOnline = function() return true end
    progressRequests(s, function() return 200, {timestamp=101, percentage=.6} end)
    s:onReaderReady()
    assert(#events == 1 and events[1].value == 60 and disk[path].last_xpointer == '/body/120')
end)

test('old holds require confirmed history and wait for timer receipts', function()
    disk[path].summary = { status = 'abandoned', modified = '2020-02-29' }
    rows = { {hash, now-400*86400, 5} }
    local s, posts = online(), {}
    s.httpRequest = function(_, method, url, p)
        assert(method == 'POST' and url:match('/api/v1/stats/koreader/pages$'))
        posts[#posts+1] = p
        if #posts == 1 then return 503 end
        return receipt(p)
    end
    assert(s:pushRecentPages(true) and #posts == 0)
    action(s, full); shown.ok_callback(); drain()
    assert(#posts == 1 and #posts[1].pages == 1 and shown.text:find('503'))
    action(s, full); shown.ok_callback(); drain()
    assert(#posts == 3 and #posts[2].pages == 1 and #posts[3].pages == 0)
    local mark = posts[3].summary
    assert(mark.status == 'abandoned' and mark.modified == '2020-02-29' and type(mark.utc_offset_minutes) == 'number')
    assert(shown.text:find('1 On hold') and shown.text:find('Errors: 0'), shown.text)
end)

for _, phase in ipairs({'sessions', 'later session batch', 'pages', 'Finished', 'annotations'}) do
    test('manual upload stops immediately on auth failure: '..phase, function()
        addBook()
        disk[path].summary, disk[path].annotations = finished, { { page = '/first' } }
        local s, calls = online(true), 0
        local later = phase == 'later session batch'
        if phase == 'sessions' or later then
            for i = 1, 21 do rows[i] = { hash, now-30000+i*1000, 20 } end
        elseif phase == 'pages' then
            rows = { { hash, now-50, 5 }, { other, now-20, 5 } }
        end
        local status = later and 403 or 401
        s.httpRequest = function(_, _, _, p)
            calls = calls+1
            if later and calls == 1 then
                local ids = {}
                for i, item in ipairs(p.items) do ids[i] = item.session_id end
                return 200, { accepted_session_ids = ids }
            end
            return status
        end
        action(s, phase == 'annotations' and notes or full); shown.ok_callback(); drain()
        assert(calls == (later and 2 or 1), 'upload continued after HTTP '..status)
        assert(shown.text:find(tostring(status)) and shown.text:lower():find('password'), shown.text)
        if later then
            assert(shown.text:find('20 sessions') and #reader(true):readUnsentSessions() == 1)
        end
    end)
end

local function finishOffline(file, busy)
    disk[file].summary = { status = 'complete', modified = '2023-11-13' }
    local s = reader(false, file)
    s._sync_in_progress = busy
    s:onCloseDocument()
end
local function pageRequests(posts)
    return function(_, _, url, p)
        if not url:match('/pages$') then return snapshot() end
        posts[#posts+1] = p
        return receipt(p)
    end
end
local function wake(posts, connect)
    local s = online(true)
    s.httpRequest = pageRequests(posts)
    if connect then s:onNetworkConnected() else s:onResume() end
    drain()
end

for _, busy in ipairs({false, true}) do
    test('offline close survives restart without statistics, busy='..tostring(busy), function()
        rows = nil
        finishOffline(path, busy)
        history[1] = nil
        disk[config_path].auto_sync = false
        local paused = {}
        wake(paused, true)
        assert(#paused == 0)
        disk[config_path].auto_sync = true
        disk[path].summary.modified = '2023-11-14'
        local posts = {}
        wake(posts, true); wake(posts)
        assert(#posts == 1 and posts[1].document == hash and #posts[1].pages == 0)
        assert(posts[1].summary.modified == '2023-11-14', 'sent cached date')
    end)
end

for _, count in ipairs({500, 501}) do
    test('automatic Finished survives close after a full batch: '..count, function()
        disk[path].summary = {status='complete', modified='2023-11-13'}
        for i = 1, count do rows[i] = {hash, now-1000+i, 1, i, count} end
        local s, posts = online(), {}
        s.httpRequest = pageRequests(posts)
        s:onCloseDocument()
        assert(#posts == 1 and #posts[1].pages == 500 and not posts[1].summary)
        wake(posts); wake(posts)
        assert(#posts == 2 and #posts[2].pages == count-500 and posts[2].summary)
    end)
end

test('temporary sidecar read failure leaves Finished retryable without blocking other books', function()
    addBook()
    finishOffline(path); finishOffline(second_path)
    local posts = {}
    mods.docsettings.open = function(self, file)
        if file == path then error('settings unavailable') end
        return open(self, file)
    end
    wake(posts)
    mods.docsettings.open = open
    wake(posts)
    assert(#posts == 2 and posts[1].document == other and posts[2].document == hash)
end)

test('stale Finished rotates past other timers and retries only the unacknowledged summary', function()
    finishOffline(path); finishOffline(path)
    rows = { { hash, now-20, 5 }, { other, now-10, 5 } }
    local posts = {}
    for i = 1, 5 do
        local s = online(true)
        s.httpRequest = function(_, _, _, p)
            posts[#posts+1] = p
            if #posts == 1 then return 200, { document = hash, accepted = #p.pages, finished = false, on_hold = true } end
            return receipt(p)
        end
        s:onResume(); drain()
        assert(#posts <= i, 'request budget exceeded')
    end
    assert(#posts == 3 and posts[1].summary and posts[2].document == other)
    assert(posts[3].document == hash and posts[3].summary and #posts[3].pages == 0)
end)

test('offline hold retries only the summary until explicitly acknowledged', function()
    disk[path].summary = { status = 'abandoned', modified = '2023-11-13' }
    reader():onCloseDocument()
    rows = { { hash, now-20, 5 } }
    local posts = {}
    for _, reply in ipairs({ {finished=true}, {finished=false, on_hold=false},
        {finished=false, on_hold='true'}, {on_hold=true} }) do
        local s = reader(true)
        s.httpRequest = function(_, _, _, p)
            posts[#posts+1] = p
            reply.document, reply.accepted = hash, #p.pages
            return 200, reply
        end
        local ok = s:pushRecentPages(false)
        assert(ok == (reply.on_hold == true), 'wrong hold receipt accepted or retry dropped')
    end
    wake(posts)
    assert(#posts == 4 and #posts[1].pages == 1)
    for i, p in ipairs(posts) do
        assert(p.summary.status == 'abandoned' and (i == 1 or #p.pages == 0))
    end
end)

test('same-day status changes supersede the previous receipt without replay', function()
    local posts = {}
    for i, status in ipairs({'complete', 'abandoned', 'complete'}) do
        disk[path].summary = { status = status, modified = '2023-11-13' }
        local s = online()
        s.httpRequest = pageRequests(posts)
        s:pullActiveAndSweep('resume', { sweep = true })
        assert(#posts == i and posts[i].summary.status == status)
        s:onCloseDocument()
        assert(#posts == i, 'acknowledged mark replayed on close')
    end
end)

for _, change in ipairs({'foreign', 'replaced', 'checksum', 'reopened', 'invalid', 'disabled', 'acknowledged'}) do
    test('pending Finished rechecks '..change..' without blocking a second book', function()
        addBook()
        local posts = {}
        if change == 'disabled' then disk[config_path].auto_sync = false end
        finishOffline(path)
        if change == 'foreign' then disk[path].spine_sync = {scope='bob', document=hash}
        elseif change == 'replaced' then files[path].digest = ('c'):rep(32)
        elseif change == 'checksum' then disk[path].partial_md5_checksum = other
        elseif change == 'reopened' then disk[path].summary.status = 'reading'
        elseif change == 'invalid' then disk[path].summary.modified = '2023-02-29'
        elseif change == 'disabled' then disk[config_path].auto_sync = true
        elseif change == 'acknowledged' then
            local s = online(true)
            s.httpRequest = pageRequests(posts)
            s:confirmBackfill('history', hash); shown.ok_callback(); drain()
            assert(#posts == 1 and posts[1].summary)
            posts = {}
        end
        finishOffline(second_path)
        history[1], history[2] = nil, nil
        wake(posts); wake(posts); wake(posts)
        assert(#posts == 1 and posts[1].document == other and posts[1].summary)
    end)
end

test('saved upload visits completed sidecars beyond the sweep and ignores both deletion directions', function()
    local s, count = online(), 0
    s.ui.annotation.annotations = { { page = '/live' } }
    for i = 1, 23 do
        local file = '/books/'..i..'.epub'
        local doc = ('%032x'):format(i)
        history[#history+1] = { file = file }
        files[file] = { digest = doc, size = 20 }
        disk[file] = { summary = finished, annotations = {
            { drawer = 'lighten', pos0 = '/x', pos1 = '/y', text = 'quote' }, { page = '/saved' } },
            spine_sync = { scope = i == 23 and 'foreign' or s.scope, document = doc, revision = 3,
                annotation_keys = { 'old' }, bookmark_keys = { 'missing' } } }
    end
    s.httpRequest = function(_, method, url, p)
        noDeletes(p)
        assert(method == 'POST' and p.bookmarks[1].pos == (url:match(hash..'$') and '/live' or '/saved'))
        if p.bookmarks[1].pos == '/saved' then assert(p.annotations[1].text == 'quote') end
        count = count + 1
        return 200, { matched = true, bookmarks = { delete = { p.bookmarks[1].key } } }
    end
    action(s, notes); assert(count == 0 and shown.ok_callback)
    shown.ok_callback(); drain()
    assert(count == 23 and #s.ui.annotation.annotations == 1)
    assert(#disk['/books/1.epub'].annotations == 2 and disk['/books/1.epub'].spine_sync.revision == 3)
end)

test('account switches constrain even confirmed history and invalidate pending confirmation', function()
    local s = online(true)
    disk[path].summary = finished
    rows = { { hash, now-20, 20 }, { other, now-200, 30 } }
    -- Even if the clock moved backwards, existing rows predate Bob's window.
    rows[3] = { ('c'):rep(32), now+60, 10 }
    action(s, full)
    local pending = shown.ok_callback
    s.settings:saveSetting('username', 'bob'); s.settings:flush(); s:activateAccount()
    now = now + 300
    rows[4] = { other, now-30, 30 }
    local seen = {}
    s.httpRequest = function(_, method, url, p)
        table.insert(seen, p)
        if p.items then return 200, { accepted_session_ids = { p.items[1].session_id } } end
        return receipt(p)
    end
    pending(); drain(); assert(#seen == 0)
    action(s, full); shown.ok_callback(); drain()
    assert(#seen == 2)
    for _, p in ipairs(seen) do
        assert(not p.summary and (p.pages and #p.pages == 1 and p.pages[1].start_time == now-30
            or p.items and #p.items == 1 and p.items[1].started_at == now-30))
    end
end)

test('switching back excludes old owned Finished marks and cancels an in-flight backfill', function()
    local s = online(true)
    disk[path].spine_sync = { scope = s.scope, document = hash }
    disk[path].summary = finished
    rows = { {hash, now-60, 30} }
    local seen = {}
    s.httpRequest = function(_, _, _, p)
        seen[#seen+1] = p
        if p.items then return 200, {accepted_session_ids={p.items[1].session_id}} end
        return receipt(p)
    end
    action(s, full); shown.ok_callback()
    while #seen == 0 and tasks[1] do table.remove(tasks, 1)() end
    for _, user in ipairs({'bob', 'alice'}) do
        s.settings:saveSetting('username', user); s:activateAccount()
    end
    drain()
    action(s, full); shown.ok_callback(); drain()
    assert(#seen == 1 and seen[1].items, 'old history reached the new account window')
end)

test('unreadable switch boundary does not release pre-existing future timers on recovery', function()
    local s = online(true)
    rows = false
    s.settings:saveSetting('username', 'bob'); s.settings:flush(); s:activateAccount()
    rows = { {other, now+60, 30} }
    now = now+100
    s = online(true)
    local sent = {}
    s.httpRequest = function(_, _, _, p)
        sent[#sent+1] = p
        if p.items then return 200, {accepted_session_ids={p.items[1].session_id}} end
        return receipt(p)
    end
    action(s, full); shown.ok_callback(); drain()
    assert(#sent == 0, 'unknown boundary treated as empty database')
    rows[2] = {other, now+10, 5}
    now = now+30
    action(s, full); shown.ok_callback(); drain()
    assert(#sent == 1 and sent[1].pages[1].start_time == now-20)
end)

test('close retries bad receipts across restarts, drains equal-time rows once and skips corrupt timers', function()
    rows = { { hash, now-100*86400, 10 }, { hash, now-80, 10, 101, 100 }, { hash, now-70, 90000 } }
    for i = 1, 502 do table.insert(rows, { hash, now-20, 5, i, 502 }) end
    local posts = {}
    for attempt = 1, 6 do
        local s = online()
        s.httpRequest = function(_, method, url, p)
            if not url:match('/pages$') then return snapshot() end
            posts[#posts+1] = copy(p.pages)
            if attempt == 1 then return 200, { document = other, accepted = #p.pages, finished = false } end
            if attempt == 2 then return 200, { document = hash, accepted = 0, finished = false } end
            if attempt == 3 then return 200, { document = hash, accepted = #p.pages } end
            return receipt(p)
        end
        s:onCloseDocument()
        assert(#posts <= attempt, 'background request budget exceeded')
    end
    assert(#posts == 5, 'missing upload, replay or invalid receipt acknowledged')
    for i = 1, 4 do assert(#posts[i] == 500 and posts[i][1].page == 1) end
    assert(#posts[5] == 2 and posts[5][1].page == 501)
end)

test('rolling timer repair finds older merges after restart, retries bad receipts and yields to new rows and marks', function()
    for i = 1, 1100 do rows[i] = {hash, now-10000, 5, i, 1200} end
    rows[1][2] = now-90*86400
    local posts = {}
    local function pass(fail)
        local before, s = #posts, online()
        s.httpRequest = function(_, _, _, p)
            posts[#posts+1] = p
            if fail then return 200, {document=hash, accepted=0, finished=false} end
            return receipt(p)
        end
        local ok = s:pushRecentPages(false)
        assert(#posts <= before+1 and #posts[#posts].pages <= 500)
        return ok
    end
    for i = 1, 8 do assert(pass()) end
    assert(#posts == 3, 'unchanged batches replayed')
    now = now+1
    rows[1][3], rows[720][3] = 30, 17
    for i = 1, 5 do if not pass(true) then break end end
    assert(#posts == 4, 'missed in-place growth beyond first chunk')
    rows[1101] = {hash, now-30, 9, 1101, 1200}
    disk[path].summary = {status='complete', modified='2023-11-14'}
    assert(pass() and posts[5].summary and posts[5].pages[1].page == 1101)
    for i = 1, 8 do assert(pass()) end
    assert(#posts == 6, 'failed repair lost or replayed')
    for _, i in ipairs({4, 6}) do
        local p = posts[i].pages[1]
        assert(#posts[i].pages == 1 and p.page == 720 and p.total_pages == 1200
            and p.start_time == rows[720][2] and p.duration == 17)
    end
end)

test('a book with new timers every pass still repairs old growth without displacing fresh rows', function()
    for i = 1, 502 do rows[i] = {hash, now-3000+i, 2} end
    local s, posts = online(), {}
    s.httpRequest = pageRequests(posts)
    assert(s:pushRecentPages(true)); assert(s:pushRecentPages(true))
    rows[1][3], rows[2][3] = 15, 10
    local repairs = {}
    for _, fresh in ipairs({499, 1, 1, 1, 1}) do
        local before, first = #posts, #rows+1
        for i = first, first+fresh-1 do rows[i] = {hash, now-3000+i, 2} end
        assert(s:pushRecentPages(true))
        local pages = posts[#posts].pages
        assert(#posts == before+1 and #pages <= 500)
        for i = 1, fresh do assert(pages[i].start_time == rows[first+i-1][2]) end
        for i = fresh+1, #pages do repairs[#repairs+1] = pages[i].duration end
    end
    assert(#repairs == 2 and repairs[1] == 15 and repairs[2] == 10, 'continuous reading starved repairs')
end)

test('rejected repair stays separate from the next forward upload', function()
    rows = {{hash, now-40, 2}, {hash, now-30, 2}}
    local s, posts = online(), {}
    s.httpRequest = pageRequests(posts)
    assert(s:pushRecentPages(true))
    rows[1][3] = 12
    s.httpRequest = function() return 503 end
    assert(not s:pushRecentPages(true))
    rows[3] = {hash, now-20, 2}
    s = online(); s.httpRequest = pageRequests(posts)
    assert(s:pushRecentPages(true))
    assert(#posts[2].pages == 1 and posts[2].pages[1].start_time == now-20)
    assert(s:pushRecentPages(true))
    assert(#posts[3].pages == 1 and posts[3].pages[1].duration == 12)
end)

test('older merges respect account row boundary and do not preempt another book', function()
    rows = {{hash, now+10, 4}}
    local s = online(true)
    s.settings:saveSetting('username', 'bob'); s:activateAccount()
    now = now+100
    rows[2], rows[3] = {hash, now-30, 4}, {hash, now-20, 4}
    local posts = {}
    s.httpRequest = pageRequests(posts)
    assert(s:pushRecentPages(false) and #posts[1].pages == 2)
    rows[1][3], rows[2][3] = 10, 12
    rows[4] = {other, now-10, 5}
    for i = 1, 5 do assert(s:pushRecentPages(false)) end
    assert(posts[2].document == other)
    assert(#posts == 3 and #posts[3].pages == 1 and posts[3].pages[1].duration == 12)
end)

test('Finished blocks pending progress even on suspend; stale receipt retries, invalid dates stay local', function()
    turn()
    local posts, progress = {}, 0
    for _, date in ipairs({'2023-02-29', '2023-11-14', '2023-11-14', '2023-11-14'}) do
        disk[path].summary = { status = 'complete', modified = date }
        local s = online()
        s.httpRequest = function(_, method, url, p)
            if url:match('/syncs/progress') then progress = progress+1 end
            if not url:match('/pages$') then return snapshot() end
            posts[#posts+1] = p
            return 200, { document = hash, accepted = 0, finished = #posts > 1 }
        end
        local before = #posts
        s:onSuspend(); assert(#posts == before)
        s:onCloseDocument()
    end
    assert(progress == 0, 'progress overwrote explicit completion')
    assert(#posts == 2 and posts[1].summary.modified == '2023-11-14' and #posts[1].pages == 0)
end)

test('hold blocks pending turns, delayed jumps and closed-book progress even with an invalid date', function()
    turn()
    disk[config_path].auto_apply_progress = false
    local s = online()
    local remote = { document = hash, partial_md5 = hash, timestamp = now, progress = '/body/9', percentage = 0.9 }
    s.httpRequest = function() return 200, remote end
    assert(s:pullCurrentProgress())
    s.ui.doc_settings:saveSetting('summary', { status = 'abandoned', modified = '2023-02-29' })
    s.ui.doc_settings:flush()
    shown.ok_callback()
    assert(s:getCurrentProgress() == '/body/6')
    local requests = 0
    s.httpRequest = function(_, _, url)
        if url:match('/syncs/progress') or url:match('/pages$') then requests = requests+1 end
        return snapshot()
    end
    s:manualSync()
    assert(shown.text:find('On hold') and shown.text:find('Invalid'), shown.text)
    s:onSuspend(); s:onCloseDocument()
    assert(requests == 0, 'sent progress or an invalid hold')
    s = reader(true)
    assert(s:syncInProgressBooks()) -- unexpected batch request fails the test
    s:seedDownloadedBookState(path, remote)
    assert(disk[path].last_xpointer == '/body/6')
end)

test('a rejected first session batch cannot starve later checkpoints or the last partial batch', function()
    local start, accepted = now-50000, {}
    for i = 1, 41 do rows[i] = { hash, start+i*1000, 30 } end
    for i = 1, 4 do
        local s = reader(true)
        s.httpRequest = function(_, _, _, p)
            if p.items[1].started_at == start+1000 then return 500 end
            local ids = {}
            for _, item in ipairs(p.items) do
                accepted[item.started_at] = true
                ids[#ids+1] = item.session_id
            end
            return 200, { accepted_session_ids = ids }
        end
        s:pushReadingSessions({ max_batches = 2 })
    end
    assert(accepted[start+21000] and accepted[start+41000], 'later session batch starved')
end)

test('background rotates past failures, skips foreign closed books and tracks growing timers', function()
    local foreign = ('0'):rep(32)
    files[path].digest = foreign
    disk[path].spine_sync = { scope = 'someone else', document = foreign }
    rows = { { foreign, now-40, 10 }, { hash, now-20, 5 }, { other, now-10, 3 } }
    local posts = {}
    for i = 1, 5 do
        local s = online(true)
        if i == 4 then rows[3][3] = 7 end
        s.httpRequest = function(_, _, url, p)
            if url:match('/pages$') then
                posts[#posts+1] = p
                if p.document == hash then return 503 end
                return receipt(p)
            end
            return 200, { books = {} }
        end
        s:pullActiveAndSweep('resume', { sweep = true })
    end
    assert(posts[1].document == hash and posts[2].document == other, 'foreign book uploaded or later book blocked')
    assert(posts[4].document == other and posts[4].pages[1].duration == 7)
end)

test('book retry requires confirmation and uploads only that book after a restart', function()
    rows = { { hash, now-110*86400, 30 }, { other, now-120*86400, 20 } }
    local s = online(true)
    s.httpRequest = function(_, _, url, p)
        if p.items then return 200, { accepted_session_ids = { p.items[1].session_id, p.items[2].session_id } } end
        if p.document == hash then return 503 end
        return receipt(p)
    end
    action(s, full); shown.ok_callback(); drain()
    assert(shown.text:match('503'), 'hidden page error')
    s = online(true)
    local posts = {}
    s.httpRequest = function(_, _, url, p)
        posts[#posts+1] = p
        if p.items then return 200, { accepted_session_ids = { p.items[1].session_id } } end
        return receipt(p)
    end
    action(s, 'Book diagnostics and retry')
    for _, item in ipairs(shown.item_table) do
        if item.text:find(hash:sub(1,12)) then item.callback(); break end
    end
    local actions = shown.item_table
    actions[1].callback()
    assert(shown.text:match('503'), 'failure not attributed to the book')
    actions[2].callback()
    assert(#posts == 0 and shown.ok_callback)
    shown.ok_callback(); drain()
    assert(#posts == 2 and #posts[1].items == 1 and posts[1].items[1].document == hash and posts[2].document == hash)
end)

test('suspend cancels queued confirmed work without resuming historical uploads', function()
    local s, requests = online(true), 0
    rows = { { hash, now-200*86400, 20 } }
    s.httpRequest = function() requests = requests + 1 end
    action(s, full); shown.ok_callback()
    assert(#tasks > 0)
    s:onSuspend(); drain()
    assert(requests == 0)
    action(s, full); assert(shown.ok_callback, 'cancelled job still blocking sync')
end)

test('a live Finished summary with no page rows syncs on reconnect and does not replay', function()
    disk[path].summary = { status = 'complete', modified = '2023-11-13' }
    local count = 0
    for i = 1, 2 do
        local s = online()
        s.httpRequest = function(_, _, url, p)
            if url:match('/pages$') then
                assert(p.summary.status == 'complete' and #p.pages == 0)
                count = count + 1
                return receipt(p)
            end
            return snapshot()
        end
        s:pullActiveAndSweep('network_connected', { sweep = true, push_sessions = true })
    end
    assert(count == 1, 'summary requires a statistics row or replays')
end)

local book = { id = 'test', partial_md5 = other, file_name = 'Test.epub', size_bytes = 100 }
test('same filename, different edition; subsequent lookup by verified digest', function()
    local s = reader(true)
    local idx = s:buildLocalBookIndex()
    idx.by_hash[other] = path -- stale index after replacement with the same stat
    idx.by_filename['test.epub'] = path
    assert(not s:findLocalBook(book, idx), 'name overrode hash')
    s.httpDownloadFile = function(_, _, p) files[p] = { size = 100, digest = other }; return 200 end
    local dest, downloaded = s:downloadBookToDevice(book, idx)
    assert(downloaded and dest ~= path and files[path].digest == hash)
    assert(files[dest].digest == other and s:findLocalBook(book, idx) == dest)
end)

test('destination created during download is never overwritten', function()
    files, disk[path] = {}, nil
    local s = reader(true)
    s.httpDownloadFile = function(_, _, p)
        files[p] = { size = 100, digest = other }
        files[path] = { size = 100, digest = hash }
        return 200
    end
    local dest = s:downloadBookToDevice(book)
    assert(not dest and files[path].digest == hash and not files[path..'.part'])
end)

for _, staged in ipairs({ { size = 100, digest = hash }, { size = 99, digest = other }, { size = 100 } }) do
    test('reject invalid staged bytes before rename or seeding', function()
        files, disk[path] = {}, nil
        local s = reader(true)
        local idx = s:buildLocalBookIndex()
        s.httpDownloadFile = function(_, _, p) files[p] = staged; return 200 end
        local dest, _, err = s:downloadBookToDevice(book, idx)
        assert(not dest and err and not next(files) and not idx.by_hash[other])
    end)
end
assert(failures == 0, failures..' of '..n..' KOReader tests failed')
print(n..' KOReader tests passed')
