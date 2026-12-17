package library

// Start after the highest finished index, not necessarily index + 1: a
// collection may have gaps and fractional volumes. Don't advance a series
// while the reader has any of its books in progress. Select one successor
// per series before ListBooks counts or pages the results.
const nextInSeriesFilter = `b.id IN (
	SELECT DISTINCT ON (candidate.series_name) candidate.id
	FROM books candidate
	JOIN (
		SELECT volume.series_name, max(volume.series_index) AS last_finished
		FROM reading_progress progress
		JOIN books volume ON volume.id = progress.book_id
		WHERE progress.user_id = ? AND progress.status IN ('finished', 'reading')
		  AND btrim(volume.series_name) <> ''
		GROUP BY volume.series_name
		HAVING NOT bool_or(progress.status = 'reading')
	) completed ON completed.series_name = candidate.series_name
	WHERE candidate.series_index > completed.last_finished
	ORDER BY candidate.series_name, candidate.series_index, lower(candidate.sort_title), candidate.id
)`
