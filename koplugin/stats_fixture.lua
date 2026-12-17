-- Adapt system SQLite to KOReader's prepare/step interface. Exercise actual
-- ordering, joins, limits and cursor predicates rather than mocking each query.
local ffi = require('ffi')
local found, sql = pcall(ffi.load, 'sqlite3')
if not found then sql = ffi.load('libsqlite3.so.0') end
ffi.cdef[[
    typedef struct sqlite3 sqlite3;
    typedef struct sqlite3_stmt sqlite3_stmt;
    int sqlite3_open(const char*, sqlite3**);
    int sqlite3_close(sqlite3*);
    const char *sqlite3_errmsg(sqlite3*);
    int sqlite3_exec(sqlite3*,const char*,void*,void*,void*);
    int sqlite3_prepare_v2(sqlite3*,const char*,int,sqlite3_stmt**,void*);
    int sqlite3_step(sqlite3_stmt*);
    int sqlite3_column_count(sqlite3_stmt*);
    int sqlite3_column_type(sqlite3_stmt*,int);
    int64_t sqlite3_column_int64(sqlite3_stmt*,int);
    const unsigned char *sqlite3_column_text(sqlite3_stmt*,int);
    int sqlite3_finalize(sqlite3_stmt*);
]]

return function(rows)
    local ptr = ffi.new('sqlite3*[1]')
    assert(sql.sqlite3_open(':memory:', ptr) == 0)
    local db = ptr[0]
    local function check(rc)
        if rc ~= 0 then error(ffi.string(sql.sqlite3_errmsg(db))) end
    end
    local setup = { [[
        CREATE TABLE book(id INTEGER PRIMARY KEY, md5 TEXT);
        CREATE TABLE page_stat_data(id_book INTEGER, page INTEGER NOT NULL DEFAULT 0,
            start_time INTEGER NOT NULL DEFAULT 0, duration INTEGER NOT NULL DEFAULT 0,
            total_pages INTEGER NOT NULL DEFAULT 0, UNIQUE(id_book, page, start_time),
            FOREIGN KEY(id_book) REFERENCES book(id));
        CREATE INDEX page_stat_data_start_time ON page_stat_data(start_time);
    ]] }
    local ids = {}
    for i, r in ipairs(rows) do
        if not ids[r[1]] then
            ids[r[1]] = i
            setup[#setup+1] = ("INSERT INTO book VALUES(%d,'%s');"):format(i, r[1])
        end
        setup[#setup+1] = ('INSERT INTO page_stat_data VALUES(%d,%d,%d,%d,%d);')
            :format(ids[r[1]], r[4] or 1, r[2], r[3], r[5] or 100)
    end
    check(sql.sqlite3_exec(db, table.concat(setup), nil, nil, nil))
    return { close = function() check(sql.sqlite3_close(db)) end, prepare = function(_, query)
        local stmt = ffi.new('sqlite3_stmt*[1]')
        check(sql.sqlite3_prepare_v2(db, query, -1, stmt, nil))
        local count = 0
        return { close = function() check(sql.sqlite3_finalize(stmt[0])) end, step = function()
            local rc = sql.sqlite3_step(stmt[0])
            if rc == 101 then return end
            if rc ~= 100 then check(rc) end
            count = count + 1
            assert(count <= 501, 'unbounded statistics read')
            local row = {}
            for i = 1, sql.sqlite3_column_count(stmt[0]) do
                local kind = sql.sqlite3_column_type(stmt[0], i-1)
                if kind == 1 then row[i] = sql.sqlite3_column_int64(stmt[0], i-1)
                elseif kind == 3 then row[i] = ffi.string(sql.sqlite3_column_text(stmt[0], i-1)) end
            end
            return row
        end }
    end }
end
