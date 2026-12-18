package library

// Include unnumbered volumes when checking for reading activity. Only numbered
// volumes can advance a series, and the next available position can be fractional.
// Check other memberships too: a universe's next book might skip an unread
// volume of a subseries. A #0 volume keeps its place in its own series but
// isn't a prerequisite in another. Collapse shared successors before paging.
const nextInSeriesJoin = `JOIN (
	WITH volumes AS (
		SELECT se.book_id, se.name, se.position,
		       max(se.position) FILTER (WHERE p.status = 'finished') OVER series AS last_finished,
		       count(*) FILTER (WHERE p.status = 'reading') OVER series AS in_progress
		FROM book_series_entries se
		LEFT JOIN reading_progress p ON p.book_id = se.book_id AND p.user_id = ?
		WINDOW series AS (PARTITION BY se.name)
	), upcoming AS (
		SELECT *, min(position) FILTER (WHERE position <> 0) OVER (PARTITION BY name) AS next_position
		FROM volumes
		WHERE position > coalesce(last_finished, '-Infinity')
	), successors AS (
		SELECT DISTINCT ON (v.name) v.name, v.book_id
		FROM upcoming v JOIN books candidate ON candidate.id = v.book_id
		WHERE v.last_finished IS NOT NULL AND v.in_progress = 0
		  AND NOT EXISTS (
		      SELECT 1 FROM upcoming other
		      WHERE other.book_id = v.book_id AND other.name <> v.name
		        AND other.position > other.next_position
		  )
		ORDER BY v.name, v.position, lower(candidate.sort_title), v.book_id
	)
	SELECT book_id, min(name) AS name FROM successors GROUP BY book_id
) recommendation ON recommendation.book_id = b.id`
