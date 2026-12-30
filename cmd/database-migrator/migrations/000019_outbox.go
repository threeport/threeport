package migrations

import (
	"context"
	"database/sql"
	"fmt"

	goose "github.com/pressly/goose/v3"

	v0 "github.com/threeport/threeport/pkg/api/v0"
)

// outboxRetention is how long an outbox message is kept after it is published
// or abandoned before the CockroachDB row-level TTL hard deletes it. Pending
// messages never expire.
const outboxRetention = "1 day"

// init registers the migration with goose at startup.
func init() {
	goose.AddMigrationNoTxContext(Up000019, Down000019)
}

// Up000019 creates the controller notification outbox and sets a TTL on its
// published and abandoned rows. An existing table is left alone so a partial run
// can finish.
func Up000019(ctx context.Context, db *sql.DB) error {
	gormDb, err := getGormDbFromContext(ctx)
	if err != nil {
		return err
	}

	if err := createMissingTables(gormDb, dbInterfaces000019()); err != nil {
		return err
	}

	// partial row-level time-to-live: a pending message has neither timestamp, so
	// its expiration is NULL and it never expires
	if err := gormDb.Exec(fmt.Sprintf(`
		ALTER TABLE %s SET (
			ttl_expiration_expression = $$
				COALESCE(published_at, abandoned_at) + INTERVAL '%s'
			$$,
			ttl_job_cron = '@hourly'
		)
	`, (v0.OutboxMessage{}).TableName(), outboxRetention)).Error; err != nil {
		return fmt.Errorf("failed to set time-to-live on %s: %w", (v0.OutboxMessage{}).TableName(), err)
	}

	return nil
}

// Down000019 drops the outbox table.
func Down000019(ctx context.Context, db *sql.DB) error {
	gormDb, err := getGormDbFromContext(ctx)
	if err != nil {
		return err
	}

	return dropTables(gormDb, dbInterfaces000019())
}

func dbInterfaces000019() []interface{} {
	return []interface{}{
		&v0.OutboxMessage{},
	}
}
