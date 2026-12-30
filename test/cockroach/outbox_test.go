package cockroach

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	goose "github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"gorm.io/gorm"

	migrations "github.com/threeport/threeport/cmd/database-migrator/migrations"
	apiserver_lib "github.com/threeport/threeport/pkg/api-server/lib/v0"
	api_v0 "github.com/threeport/threeport/pkg/api/v0"
)

// TestOutboxMigrationBuildsTableAndIsIdempotent covers the outbox migration,
// including the row-level TTL that keeps published and abandoned messages from
// piling up.
func TestOutboxMigrationBuildsTableAndIsIdempotent(t *testing.T) {
	db := freshDatabase(t, "outbox_migration")

	//nolint:staticcheck // SA1029: the key has to match what the migration reads
	ctx := context.WithValue(context.Background(), "gormdb", db)

	require.NoError(t, migrations.Up000019(ctx, nil), "the migration builds the table")
	require.NoError(t, migrations.Up000019(ctx, nil), "a second run finds it built and changes nothing")
	require.True(t, db.Migrator().HasTable(&api_v0.OutboxMessage{}))

	// published and abandoned rows expire, and a pending message is never deleted
	assert.Equal(t, []string{"published-old", "abandoned-old"}, expiredOutboxSubjects(t, db))

	var table, createStatement string
	require.NoError(t, db.Raw("SHOW CREATE TABLE v0_outbox_messages").Row().Scan(&table, &createStatement))

	// the partial index the sweeper scans, which leaves out what it will not take
	assert.Contains(t, createStatement, "idx_outbox_pending")
	assert.Contains(t, createStatement, "abandoned_at IS NULL")

	require.NoError(t, migrations.Down000019(ctx, nil))
	assert.False(t, db.Migrator().HasTable(&api_v0.OutboxMessage{}))
}

// expiredOutboxSubjects records a message in each state, old and fresh, and
// returns the subjects of those the table's own TTL expression says have
// expired. It evaluates the expression rather than waiting for the TTL job, which
// CockroachDB runs hourly.
func expiredOutboxSubjects(t *testing.T, db *gorm.DB) []string {
	t.Helper()

	now := time.Now().UTC()
	old, fresh := now.Add(-48*time.Hour), now.Add(-time.Hour)
	for i, message := range []api_v0.OutboxMessage{
		{Subject: "pending-old"},
		{Subject: "published-old", PublishedAt: &old},
		{Subject: "published-fresh", PublishedAt: &fresh},
		{Subject: "abandoned-old", AbandonedAt: &old},
		{Subject: "abandoned-fresh", AbandonedAt: &fresh},
	} {
		message.CreatedAt = now.Add(-72 * time.Hour)
		message.Payload = []byte("{}")
		message.ObjectType = "threeport.io/v0.KubernetesWorkloadDefinition"
		message.ObjectID = uint(i + 1)
		require.NoError(t, db.Create(&message).Error)
	}

	// the table stores the expression as a quoted SQL string, which selecting it
	// unquotes
	const option = "ttl_expiration_expression="
	var quoted, expression string
	require.NoError(t, db.Raw(
		`SELECT opt FROM (
			SELECT unnest(reloptions) AS opt FROM pg_class WHERE relname = 'v0_outbox_messages'
		) WHERE opt LIKE 'ttl_expiration_expression=%'`,
	).Row().Scan(&quoted))
	require.NoError(t, db.Raw("SELECT "+strings.TrimPrefix(quoted, option)).Row().Scan(&expression))

	var subjects []string
	require.NoError(t, db.Raw(fmt.Sprintf(
		"SELECT subject FROM v0_outbox_messages WHERE (%s) < now() ORDER BY id", expression,
	)).Scan(&subjects).Error)

	return subjects
}

// outboxMigrationVersion is the goose version of the outbox migration, the
// number in the name of 000019_outbox.go.
const outboxMigrationVersion = 19

// TestMigratorCreatesOutboxTable runs the registered migrations the way the
// database-migrator job does, with goose and not by calling the migration
// functions, so it shows the outbox migration is picked up and applied by the
// install path. The API server never creates the table itself: its
// -auto-migrate flag does not migrate.
func TestMigratorCreatesOutboxTable(t *testing.T) {
	db := freshDatabase(t, "outbox_goose")

	sqlDb, err := goose.OpenDBWithDriver("postgres", fmt.Sprintf(
		"postgres://root@127.0.0.1:%s/outbox_goose?sslmode=disable", testPort,
	))
	require.NoError(t, err)
	defer sqlDb.Close()

	//nolint:staticcheck // SA1029: the key has to match what the migration reads
	ctx := context.WithValue(context.Background(), "gormdb", db)
	goose.SetTableName("threeport_goose_db_version")
	require.NoError(t, goose.RunContext(ctx, "up", sqlDb, "."))

	assert.True(t, db.Migrator().HasTable(&api_v0.OutboxMessage{}),
		"the migrator creates the outbox table on a fresh install")
	assert.True(t, db.Migrator().HasTable(&api_v0.Event{}))

	version, err := goose.GetDBVersionContext(ctx, sqlDb)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, version, int64(outboxMigrationVersion), "every migration ran, the outbox's among them")

	// an existing control plane that has every migration but the outbox's gets
	// the table, with the versions before it still recorded
	require.NoError(t, db.Migrator().DropTable(&api_v0.OutboxMessage{}))
	require.NoError(t, db.Exec(fmt.Sprintf(
		"DELETE FROM threeport_goose_db_version WHERE version_id = %d", outboxMigrationVersion,
	)).Error)
	require.NoError(t, goose.RunContext(ctx, "up", sqlDb, "."))
	assert.True(t, db.Migrator().HasTable(&api_v0.OutboxMessage{}),
		"an upgrade adds the table to a database that predates it")
}

// slowPublisher publishes slowly enough that concurrent sweepers overlap.
type slowPublisher struct {
	mu        sync.Mutex
	published map[string]int
}

func (p *slowPublisher) Publish(subj string, data []byte, opts ...nats.PubOpt) (*nats.PubAck, error) {
	time.Sleep(20 * time.Millisecond)

	p.mu.Lock()
	defer p.mu.Unlock()
	p.published[subj]++

	return &nats.PubAck{}, nil
}

// TestSweepersInDifferentReplicasDoNotPublishTheSameMessage covers two API
// replicas sweeping one outbox. Messages a sweeper has locked are skipped by
// the other, so each goes out once.
func TestSweepersInDifferentReplicasDoNotPublishTheSameMessage(t *testing.T) {
	db := freshDatabase(t, "outbox_sweepers")

	//nolint:staticcheck // SA1029: the key has to match what the migration reads
	ctx := context.WithValue(context.Background(), "gormdb", db)
	require.NoError(t, migrations.Up000019(ctx, nil))

	const messages = apiserver_lib.OutboxSweepBatchSize * 2
	for i := 0; i < messages; i++ {
		require.NoError(t, db.Create(&api_v0.OutboxMessage{
			Subject:    fmt.Sprintf("subject-%02d", i),
			Payload:    []byte("{}"),
			ObjectType: "threeport.io/v0.KubernetesWorkloadDefinition",
			ObjectID:   uint(i + 1),
			CreatedAt:  time.Now().UTC().Add(-time.Minute),
		}).Error)
	}

	publisher := &slowPublisher{published: map[string]int{}}

	// two replicas sweep at the same time until the outbox is drained
	var wg sync.WaitGroup
	var swept [2]int
	for replica := range swept {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for attempt := 0; attempt < 10; attempt++ {
				published, _, err := apiserver_lib.SweepOutbox(db, publisher, zap.NewNop())
				if err != nil {
					// a serialization failure is the sweeper's to retry on its next tick
					continue
				}
				swept[replica] += published
				if published == 0 {
					return
				}
			}
		}()
	}
	wg.Wait()

	var pending int64
	require.NoError(t, db.Model(&api_v0.OutboxMessage{}).Where("published_at IS NULL").Count(&pending).Error)
	assert.Zero(t, pending, "the sweepers drain the outbox")

	require.Len(t, publisher.published, messages)
	for subject, count := range publisher.published {
		assert.Equal(t, 1, count, "%s was published by both replicas", subject)
	}
	assert.Equal(t, messages, swept[0]+swept[1])
}
