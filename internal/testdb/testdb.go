// Package testdb lets the test suites of a package run on Postgres. With
// PANTHEON_TEST_PG_DSN set to an admin DSN, every store a test opens gets its own fresh
// database on that server, so the crash and durability tests prove the Postgres spine too.
// Without it nothing changes and tests use SQLite.
package testdb

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

var (
	counter atomic.Int64
	byDSN   sync.Map // the same SQLite path is the same database, as it is for two stores in one test
)

// Install routes every brain.OpenStore of the test binary to a fresh Postgres database
// when PANTHEON_TEST_PG_DSN is set. Call it from TestMain as testdb.Install(brain.SetTestDSNRewrite),
// and from package brain itself as testdb.Install(SetTestDSNRewrite).
func Install(set func(func(driver, dsn string) (string, string))) {
	admin := os.Getenv("PANTHEON_TEST_PG_DSN")
	if admin == "" {
		return
	}
	set(func(driver, dsn string) (string, string) {
		if driver != "sqlite" {
			return driver, dsn
		}
		shared := dsn != "" && !strings.HasPrefix(dsn, ":memory:") && !strings.Contains(dsn, "mode=memory")
		if known, ok := byDSN.Load(dsn); ok && shared {
			return "postgres", known.(string)
		}
		db, err := sql.Open("pgx", admin)
		if err != nil {
			panic(err)
		}
		defer db.Close()
		name := fmt.Sprintf("t_%d_%d_%d", os.Getpid(), time.Now().UnixNano()%1_000_000_000, counter.Add(1))
		if _, err := db.Exec("CREATE DATABASE " + name); err != nil {
			panic(fmt.Errorf("create test database: %w", err))
		}
		u, err := url.Parse(admin)
		if err != nil {
			panic(err)
		}
		u.Path = "/" + name
		if shared {
			byDSN.Store(dsn, u.String())
		}
		return "postgres", u.String()
	})
}
