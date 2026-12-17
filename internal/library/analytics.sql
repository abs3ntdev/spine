-- All history feeds streaks, records and book pace. Only daily, per-book,
-- per-device aggregates leave Postgres. Keep unlinked documents distinct.
WITH sessions AS (
    SELECT book_id, coalesce(book_id::text, lower(document_hash)) AS doc, device_id,
           started_at, ended_at, seconds, utc_offset_minutes, session_id,
           device_id = 'koreader-history' AND
               session_id ~ '^[a-f0-9]{32}:[0-9]{1,7}:[0-9]{1,7}:[0-9]+$' AS legacy
    FROM reading_sessions WHERE user_id = $1 AND seconds > 0
), coverage AS (
    -- The old companion wrote each page as a session. Keep that history,
    -- except where a measured grouped session covers the same visit.
    SELECT doc, range_agg(tstzrange(started_at, ended_at)) AS spans
    FROM sessions WHERE NOT legacy GROUP BY doc
), timers AS (
    SELECT book_id, coalesce(book_id::text, lower(document_hash)) AS doc, device_id,
           started_at, duration, utc_offset_minutes, page, total_pages, true AS native
    FROM koreader_page_stats WHERE user_id = $1
    UNION ALL
    SELECT book_id, doc, device_id, started_at, seconds, utc_offset_minutes,
           split_part(session_id, ':', 2)::int, split_part(session_id, ':', 3)::int, false
    FROM sessions WHERE legacy
), visits AS (
    -- Same visit key and tie break as the book's Sessions tab.
    SELECT DISTINCT ON (doc, started_at, page, total_pages) *,
           started_at + duration * interval '1 second' AS ended_at
    FROM timers
    ORDER BY doc, started_at, page, total_pages, duration DESC, native DESC, utc_offset_minutes, device_id
), measurements AS (
    SELECT s.book_id, s.device_id, s.started_at, s.ended_at, s.utc_offset_minutes,
           s.seconds, false AS timer, NULL::timestamptz AS covered_until
    FROM sessions s LEFT JOIN coverage c USING (doc)
    WHERE NOT legacy OR c.spans IS NULL OR NOT (c.spans && tstzrange(s.started_at, s.ended_at))
    UNION ALL
    SELECT book_id, device_id, started_at, ended_at, utc_offset_minutes, duration, true,
           max(ended_at) OVER (PARTITION BY doc ORDER BY started_at, page, total_pages
                               ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING)
    FROM visits
), local_times AS (
    SELECT book_id, device_id, seconds, timer,
           (started_at AT TIME ZONE 'UTC') + utc_offset_minutes * interval '1 minute' AS start_time,
           greatest(ended_at - started_at, seconds * interval '1 second') AS span,
           greatest(covered_until - started_at, interval '0') AS covered
    FROM measurements
), parts AS (
    -- Count starts only once. For sessions with idle gaps, prorate active
    -- seconds by elapsed time; cumulative rounding preserves the exact sum.
    -- For timers count every visit, but only its uncovered seconds.
    SELECT book_id, device_id, timer, day::date AS date, (day <= start_time)::int AS starts,
           CASE WHEN timer THEN
               greatest(0, extract(epoch FROM least(start_time + span, day + interval '1 day')
                                             - greatest(start_time + covered, day)))
           ELSE
               round(seconds * extract(epoch FROM least(span, day + interval '1 day' - start_time)) / extract(epoch FROM span))
             - round(seconds * extract(epoch FROM greatest(interval '0', day - start_time)) / extract(epoch FROM span))
           END AS seconds
    FROM local_times
    CROSS JOIN LATERAL generate_series(date_trunc('day', start_time),
        start_time + span - interval '1 microsecond', interval '1 day') AS day
), daily AS (
    SELECT date, book_id, device_id,
           coalesce(sum(seconds) FILTER (WHERE NOT timer), 0)::bigint AS seconds,
           coalesce(sum(starts) FILTER (WHERE NOT timer), 0) AS sessions,
           coalesce(sum(seconds) FILTER (WHERE timer), 0)::bigint AS page_seconds,
           coalesce(sum(starts) FILTER (WHERE timer), 0) AS pages
    FROM parts WHERE seconds > 0 OR starts > 0 GROUP BY date, book_id, device_id
)
SELECT date, book_id, coalesce(b.title, 'Unlinked book'), device_id, seconds, sessions, page_seconds, pages
FROM daily LEFT JOIN books b ON b.id = book_id
ORDER BY date, b.title, book_id, device_id
