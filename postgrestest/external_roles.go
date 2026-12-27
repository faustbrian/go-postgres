package postgrestest

import (
	"context"
	"errors"
	"sync"

	"github.com/jackc/pgx/v5"
)

// PostgreSQL roles are cluster-wide, not scoped to the database in the URL.
// All fixtures on a service participate, including generated ones that do not
// request a sweep. A batch spans the first registration through the last DROP.
// The mutex protects membership and transitions only, never network I/O.
var fixtures = struct {
	sync.Mutex
	servers map[string]*fixtureBatch
}{servers: make(map[string]*fixtureBatch)}

type fixtureBatch struct {
	server     string
	active     map[*externalFixture]struct{}
	initial    []uint32
	changed    chan struct{}
	transition bool
}

func clusterID(ctx context.Context, conn *pgx.Conn) (string, error) {
	var server string
	err := conn.QueryRow(ctx, `SELECT system_identifier::text FROM pg_catalog.pg_control_system()`).Scan(&server)
	return server, externalError(ctx, "identify external PostgreSQL cluster", err)
}

func (f *externalFixture) register(ctx context.Context, sweep bool) error {
	server, err := clusterID(ctx, f.admin)
	if err != nil {
		return err
	}
	for {
		fixtures.Lock()
		batch := fixtures.servers[server]
		if batch == nil {
			batch = &fixtureBatch{server: server, active: make(map[*externalFixture]struct{}), changed: make(chan struct{})}
			fixtures.servers[server] = batch
		}
		if batch.transition || batch.conflicts(f) {
			changed := batch.changed
			fixtures.Unlock()
			select {
			case <-changed:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		// Reserve both names before CREATE ROLE, not after CREATE DATABASE:
		// another fixture may finish during either statement.
		batch.active[f] = struct{}{}
		f.batch = batch
		if !sweep || batch.initial != nil {
			fixtures.Unlock()
			return nil
		}
		batch.transition = true
		fixtures.Unlock()

		initial, err := roleIDs(ctx, f.admin)
		fixtures.Lock()
		if err == nil {
			batch.initial = initial
		}
		batch.transition = false
		batch.notify()
		fixtures.Unlock()
		return err
	}
}

func (b *fixtureBatch) conflicts(f *externalFixture) bool {
	for other := range b.active {
		if f.database == other.database || f.role != "" && f.role == other.role {
			return true
		}
	}
	return false
}

func (b *fixtureBatch) notify() {
	close(b.changed)
	b.changed = make(chan struct{})
}

func (f *externalFixture) release(ctx context.Context) error {
	b := f.batch
	if b == nil {
		return nil
	}
	fixtures.Lock()
	delete(b.active, f)
	if len(b.active) != 0 {
		b.notify()
		fixtures.Unlock()
		return nil
	}

	// Do not admit another opener until the final sweep has finished.
	b.transition = true
	fixtures.Unlock()
	defer func() {
		fixtures.Lock()
		delete(fixtures.servers, b.server)
		b.notify()
		fixtures.Unlock()
	}()
	if b.initial == nil {
		return nil
	}
	return dropCreatedRoles(ctx, f.admin, b.initial)
}

func roleIDs(ctx context.Context, admin *pgx.Conn) ([]uint32, error) {
	rows, err := admin.Query(ctx, `SELECT oid FROM pg_catalog.pg_roles`)
	if err != nil {
		return nil, externalError(ctx, "read original roles", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		return nil, externalError(ctx, "read original roles", err)
	}
	return ids, nil
}

func dropCreatedRoles(ctx context.Context, admin *pgx.Conn, initial []uint32) error {
	// An OID survives a rename, unlike rolname. Only disposable clusters
	// reserved for this process may opt into ownership of the difference.
	rows, err := admin.Query(ctx, `SELECT rolname FROM pg_catalog.pg_roles WHERE oid <> ALL($1::oid[])`, initial)
	if err != nil {
		return externalError(ctx, "identify created roles", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return externalError(ctx, "identify created roles", err)
	}
	var failures []error
	for _, name := range names {
		if _, err := admin.Exec(ctx, "DROP ROLE "+pgx.Identifier{name}.Sanitize()); err != nil {
			failures = append(failures, externalError(ctx, "drop created role", err))
		}
	}
	return errors.Join(failures...)
}
