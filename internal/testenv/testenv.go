// Package testenv gives integration tests a real PostgreSQL and Redis, started
// in Docker with testcontainers-go. Skip these tests with `go test -short`.
package testenv

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/chamithkaveesha/Chess/internal/store"
)

const startTimeout = 2 * time.Minute

var (
	pool *pgxpool.Pool
	rdb  *redis.Client

	databaseURL, redisURL string
)

// Main runs a package's tests with one PostgreSQL and one Redis. Call it from
// TestMain and exit with what it returns.
func Main(m *testing.M) int {
	flag.Parse()
	if testing.Short() {
		return m.Run()
	}
	stop, err := start()
	defer stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "integration tests need Docker (skip them with -short):", err)
		return 1
	}
	return m.Run()
}

// Open returns the database and an empty Redis. PostgreSQL is not emptied: tests
// create their own users. Tests that call Open must not run in parallel.
func Open(t *testing.T) (*store.DB, *redis.Client) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test")
	}
	if err := rdb.FlushDB(t.Context()).Err(); err != nil {
		t.Fatal(err)
	}
	return store.NewDB(pool), rdb
}

// URLs returns where PostgreSQL and Redis are, for tests that start servers of
// their own.
func URLs() (database, redis string) { return databaseURL, redisURL }

func start() (stop func(), err error) {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()

	var pg, rd *testcontainers.DockerContainer
	stop = func() {
		if pool != nil {
			pool.Close()
		}
		if rdb != nil {
			_ = rdb.Close()
		}
		// Terminating a container that never started does nothing.
		_ = testcontainers.TerminateContainer(pg)
		_ = testcontainers.TerminateContainer(rd)
	}

	var pgErr, rdErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		pg, pgErr = testcontainers.Run(ctx, "postgres:17-alpine",
			testcontainers.WithExposedPorts("5432/tcp"),
			testcontainers.WithEnv(map[string]string{"POSTGRES_PASSWORD": "test"}),
			testcontainers.WithWaitStrategyAndDeadline(startTimeout,
				// The image starts the server twice; the second one is for real.
				wait.ForLog("database system is ready to accept connections").WithOccurrence(2),
				wait.ForListeningPort("5432/tcp")),
		)
	})
	wg.Go(func() {
		rd, rdErr = testcontainers.Run(ctx, "redis:8-alpine",
			testcontainers.WithExposedPorts("6379/tcp"),
			testcontainers.WithWaitStrategyAndDeadline(startTimeout, wait.ForListeningPort("6379/tcp")),
		)
	})
	wg.Wait()
	if pgErr != nil {
		return stop, pgErr
	}
	if rdErr != nil {
		return stop, rdErr
	}

	pgAddr, err := pg.PortEndpoint(ctx, "5432/tcp", "")
	if err != nil {
		return stop, err
	}
	databaseURL = "postgres://postgres:test@" + pgAddr + "/postgres?sslmode=disable"
	if pool, err = store.OpenPostgres(ctx, databaseURL); err != nil {
		return stop, err
	}
	rdAddr, err := rd.PortEndpoint(ctx, "6379/tcp", "")
	if err != nil {
		return stop, err
	}
	redisURL = "redis://" + rdAddr + "/0"
	if rdb, err = store.OpenRedis(ctx, redisURL); err != nil {
		return stop, err
	}
	return stop, migrate(ctx)
}

func migrate(ctx context.Context) error {
	_, self, _, _ := runtime.Caller(0)
	files, err := filepath.Glob(filepath.Join(filepath.Dir(self), "../../migrations/*.up.sql"))
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no migrations found")
	}
	slices.Sort(files)
	for _, f := range files {
		sql, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(f), err)
		}
	}
	return nil
}
