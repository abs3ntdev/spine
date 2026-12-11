package jobs

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/abs3ntdev/spine/internal/acquisition"
)

type recoverDownloadsArgs struct{}

func (recoverDownloadsArgs) Kind() string { return "recover_downloads" }

type recoverDownloadsWorker struct {
	river.WorkerDefaults[recoverDownloadsArgs]
	deps Deps
}

// The submission format is fixed at migration, not inferred from an empty
// qBittorrent result. A shared legacy tag is unusable without a pinned hash.
func monitorTag(id uuid.UUID, kind string) string {
	switch kind {
	case "full":
		return acquisition.DownloadTag(id)
	case "legacy":
		return "spine-" + id.String()[:12]
	default:
		return ""
	}
}

// The download is durable before submission, but submission and River insertion
// cannot commit together. Reattach monitors after crashes, failed inserts and
// exhausted retries. Never resubmit a torrent. River deduplicates concurrent inserts.
func (w *recoverDownloadsWorker) Work(ctx context.Context, _ *river.Job[recoverDownloadsArgs]) error {
	return w.recover(ctx, river.ClientFromContext[pgx.Tx](ctx))
}

func (w *recoverDownloadsWorker) recover(ctx context.Context, client *river.Client[pgx.Tx]) error {
	rows, err := w.deps.Pool.Query(ctx, `SELECT id, qbit_tag_kind FROM downloads d
		WHERE status IN ('queued', 'downloading', 'importing') AND updated_at < now() - interval '1 minute'
		AND NOT EXISTS (SELECT 1 FROM river_job j WHERE j.kind = 'monitor_download'
			AND j.state IN ('available', 'running', 'scheduled', 'retryable', 'pending')
			AND j.args->>'download_id' = d.id::text)
		ORDER BY updated_at LIMIT 100`)
	if err != nil {
		return fmt.Errorf("find missing monitors: %w", err)
	}
	type missingMonitor struct {
		ID      uuid.UUID
		TagKind string
	}
	missing, err := pgx.CollectRows(rows, pgx.RowToStructByPos[missingMonitor])
	if err != nil || len(missing) == 0 {
		return err
	}
	jobs := make([]river.InsertManyParams, 0, len(missing))
	for _, dl := range missing {
		jobs = append(jobs, river.InsertManyParams{Args: MonitorDownloadArgs{
			DownloadID: dl.ID, Tag: monitorTag(dl.ID, dl.TagKind),
		}})
	}
	_, err = client.InsertMany(ctx, jobs)
	return err
}
