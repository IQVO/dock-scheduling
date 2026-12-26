// Package postgres provides pgxpool-backed implementations of the outbound
// ports (the appointment and calendar repositories, the local-copy views, the outbox EventPublisher
// and the UnitOfWork) plus a golang-migrate runner over the SQL migrations
// EMBEDDED in the top-level migrations package, so the binary needs no
// migrations directory on disk.
package postgres

import (
	"context"

	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/pgtrace"
)

// MaxConns is this adapter's per-process connection ceiling.
const MaxConns = 10

// StatementTimeout bounds how long a single query may hold a connection:
// every statement here is a single-row read/write, one owner lookup or one
// bounded list.
const StatementTimeout = "5s"

// NewPool opens a connection pool against databaseURL with MaxConns and
// StatementTimeout applied to every connection.
func NewPool(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}

	config.MaxConns = MaxConns
	// Query spans without parameter values (otelpgx does not record them
	// unless asked to).
	config.ConnConfig.Tracer = pgtrace.New()
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET statement_timeout = '"+StatementTimeout+"'")
		return err
	}

	return tracedPool(ctx, config)
}

// tracedPool opens the pool and reports its statistics as metrics.
func tracedPool(ctx context.Context, config *pgxpool.Config) (*pgxpool.Pool, error) {
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	if err := otelpgx.RecordStats(pool); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}
