-- From koplugin/: luajit sync_test.lua. No device, network or Lua rocks needed.
local path, hash, other = '/books/Test.epub', ('a'):rep(32), ('b'):rep(32)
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
        readSetting = function(_, k) return data[k] end,
        saveSetting = function(_, k, v) data[k] = v end,
        delSetting = function(_, k) data[k] = nil end,
        flush = function(self)
            if self.fail == 'throw' then error('disk full') end
            if self.fail == 'false' then return false end
            if self.fail == 'nil' then return nil end
            disk[name] = copy(data)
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
mods['ui/uimanager'] = { show = noop }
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
mods['lua-ljsqlite3/init'] = { open = function()
    return { close = noop, prepare = function()
        local i = 0
        return { close = noop, step = function() i = i + 1; return rows[i] end }
    end }
end }
io.open = function(p)
    if p == '/settings/statistics.sqlite3' then return { close = noop } end
end
os.time = function() return now end
os.rename = function(a, b) files[b], files[a] = files[a], nil; return true end
os.remove = function(p) files[p] = nil end
local Spine = dofile('spine.koplugin/main.lua')
local function reader(closed)
    local ds = open(nil, path)
    local ui = { document = { file = path }, doc_settings = ds,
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
    now, rows, history, fail_sidecar = 1700000000, {}, { { file = path } }, nil
    mods.readhistory = { hist = history }
    files = { [path] = { digest = hash, size = 100 } }
    disk = {
        ['/settings/spine_sync.lua'] = { server_url = 'https://one', username = 'alice', auth_key = 'key',
            device_id = 'reader', download_dir = '/books' },
        [path] = { last_xpointer = '/body/1', percent_finished = 0.1 },
    }
    n = n + 1
    local ok, err = xpcall(fn, debug.traceback)
    if not ok then failures = failures + 1; print(name, err) end
end

local ann = { key = 'ann', datetime = '2026-01-01 00:00:00', pos0 = '/body/a', pos1 = '/body/b', text = 'quote' }
local bm = { key = 'bm', pos = '/body/c', note = 'bookmark' }
local function snapshot()
    return 200, { matched = true, annotations = { upsert = { ann } }, bookmarks = { upsert = { bm } } }
end
local function noDeletes(p)
    assert(#(p.known_annotation_keys or {}) == 0 and #(p.known_bookmark_keys or {}) == 0, 'unsafe deletion baseline')
end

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
        ds.fail = nil
        s.httpRequest = function(_, _, _, p) noDeletes(p); return snapshot() end
        assert(s:syncCurrentDocument())
        assert(#disk[path].annotations == 2)
    end)
end

local function turn()
    local s, ds = reader()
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

test('UTF-8 truncation echoes preserve local tails but not unrelated edits', function()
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
