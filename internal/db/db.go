package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"regexp"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
)

//go:embed migrations/*.sql
var MigrationsFS embed.FS

var validSchemaRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

func validateSchema(schema string) error {
	if schema == "" {
		return nil
	}
	if !validSchemaRe.MatchString(schema) {
		return fmt.Errorf("invalid database schema identifier %q", schema)
	}
	return nil
}

// Open pins the pool's search_path to the configured schema, if provided,
// and verifies connectivity with Ping.
func Open(ctx context.Context, databaseURL, schema string) (*pgxpool.Pool, error) {
	if err := validateSchema(schema); err != nil {
		return nil, err
	}

	poolCfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}

	if schema == "public" && poolCfg.ConnConfig.RuntimeParams["search_path"] != "" {
		if err := checkLegacySearchPath(ctx, poolCfg.ConnConfig); err != nil {
			return nil, err
		}
	}

	if schema != "" {
		if poolCfg.ConnConfig.RuntimeParams == nil {
			poolCfg.ConnConfig.RuntimeParams = make(map[string]string)
		}
		// Match the quoted identifiers used by CREATE SCHEMA and River.
		poolCfg.ConnConfig.RuntimeParams["search_path"] = pgx.Identifier{schema}.Sanitize()
	}

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("open database pool: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}

	return pool, nil
}

// Older releases honored the URL's search_path for public. Let PostgreSQL
// resolve quoted names and fallback schemas before pinning the pool.
func checkLegacySearchPath(ctx context.Context, cfg *pgx.ConnConfig) error {
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return errors.New("cannot connect to check the previous database search_path")
	}
	defer conn.Close(ctx)

	// Both tables date back to Spine's first migration. Check their visibility
	// rather than matching unrelated applications' users or Goose tables.
	var schema string
	err = conn.QueryRow(ctx, `
		SELECT n.nspname
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.oid IN (pg_catalog.to_regclass('books'), pg_catalog.to_regclass('unlinked_kosync_progress'))
		  AND n.nspname <> 'public'
		GROUP BY n.nspname HAVING count(*) = 2`).Scan(&schema)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return errors.New("cannot check the previous database search_path for Spine tables")
	}
	return fmt.Errorf("pinning public would hide Spine tables in schema %q selected by search_path; "+
		"set SPINE_DATABASE_SCHEMA to that schema or remove search_path to use public", schema)
}

// Migrate ensures the target schema exists (if custom), runs River queue
// migrations, and applies all embedded Goose SQL migrations.
func Migrate(ctx context.Context, pool *pgxpool.Pool, schema string) error {
	if err := validateSchema(schema); err != nil {
		return err
	}

	if schema != "" && schema != "public" {
		stmt := fmt.Sprintf("CREATE SCHEMA IF NOT EXISTS %s", pgx.Identifier{schema}.Sanitize())
		if _, err := pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("ensure schema %q: %w", schema, err)
		}
	}

	migrator, err := rivermigrate.New(riverpgxv5.New(pool), &rivermigrate.Config{
		Schema: schema,
	})
	if err != nil {
		return fmt.Errorf("create river migrator: %w", err)
	}
	if _, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		return fmt.Errorf("run river migrations: %w", err)
	}

	sqlDB := stdlib.OpenDBFromPool(pool)
	defer sqlDB.Close()

	goose.SetBaseFS(MigrationsFS)
	if err := goose.SetDialect("postgres"); err != nil {
		return fmt.Errorf("set goose dialect: %w", err)
	}
	if err := goose.UpContext(ctx, sqlDB, "migrations"); err != nil {
		return fmt.Errorf("run goose migrations: %w", err)
	}

	return nil
}

// NullUUID safely converts a nullable *uuid.UUID for bqb/database/sql arguments.
// Passing a typed nil *uuid.UUID directly to bqb triggers a panic when bqb calls
// the value-receiver driver.Valuer method on a nil pointer.
func NullUUID(id *uuid.UUID) uuid.NullUUID {
	if id == nil {
		return uuid.NullUUID{}
	}
	return uuid.NullUUID{UUID: *id, Valid: true}
}
