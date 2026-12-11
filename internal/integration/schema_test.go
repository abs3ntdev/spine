//go:build integration

package integration_test

import (
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/jobs"
)

func TestDatabaseSchema(t *testing.T) {
	adminURL := strings.TrimSpace(os.Getenv("TEST_POSTGRES_URL"))
	if adminURL == "" {
		t.Skip("TEST_POSTGRES_URL is not set")
	}

	for _, schema := range []string{"SpineBooks", "public"} {
		t.Run(schema, func(t *testing.T) {
			ctx := t.Context()
			databaseURL, _ := createIsolatedDatabase(t, ctx, adminURL)
			u, err := url.Parse(databaseURL)
			if err != nil {
				t.Fatal(err)
			}
			// The configured schema must win even when the URL specifies a different path.
			query := u.Query()
			query.Set("search_path", "other")
			u.RawQuery = query.Encode()
			pool, err := db.Open(ctx, u.String(), schema)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			if err := db.Migrate(ctx, pool, schema); err != nil {
				t.Fatal(err)
			}

			var current string
			var tables int
			err = pool.QueryRow(ctx, `
				SELECT current_schema(), count(*) FROM pg_tables WHERE schemaname = current_schema()
				AND tablename IN ('users', 'goose_db_version', 'river_job', 'river_migration')`).Scan(&current, &tables)
			if err != nil {
				t.Fatal(err)
			}
			if current != schema {
				t.Fatalf("current schema = %q, want %q", current, schema)
			}
			if tables != 4 {
				t.Fatalf("found %d of 4 expected Spine, Goose and River tables in %q", tables, schema)
			}

			client, err := jobs.NewClient(ctx, pool, jobs.Deps{Config: &config.Config{DatabaseSchema: schema}})
			if err != nil {
				t.Fatal(err)
			}
			job, err := client.Insert(ctx, jobs.CleanupArgs{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			var id int64
			err = pool.QueryRow(ctx, `SELECT id FROM river_job WHERE id = $1`, job.Job.ID).Scan(&id)
			if err != nil {
				t.Fatalf("read queued job through pool: %v", err)
			}
		})
	}
}
