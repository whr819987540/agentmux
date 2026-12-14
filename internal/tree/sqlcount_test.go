package tree

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/whr-pc/agentmux/internal/store"
)

// countingSQLDriver wraps modernc's "sqlite" driver and records every statement the
// store runs, so tests can hold a poll to a statement budget (R3-L-23).
type countingSQLDriver struct {
	base driver.Driver

	mu    sync.Mutex
	on    bool
	stmts []string
}

var (
	sqlCounterOnce sync.Once
	sqlCounter     *countingSQLDriver
)

const countingSQLDriverName = "sqlite-counting"

// openCountingStore opens a store whose statements are recorded by the returned
// counter (between start and take).
func openCountingStore(t *testing.T) (*store.Store, *countingSQLDriver) {
	t.Helper()
	sqlCounterOnce.Do(func() {
		db, err := sql.Open("sqlite", "")
		if err != nil {
			panic(err)
		}
		sqlCounter = &countingSQLDriver{base: db.Driver()}
		_ = db.Close()
		sql.Register(countingSQLDriverName, sqlCounter)
	})
	st, err := store.OpenWithDriver(filepath.Join(t.TempDir(), "state.db"), countingSQLDriverName)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = st.Close()
		sqlCounter.take()
	})
	return st, sqlCounter
}

func (d *countingSQLDriver) start() {
	d.mu.Lock()
	d.on, d.stmts = true, nil
	d.mu.Unlock()
}

// take stops recording and returns the statements recorded since start.
func (d *countingSQLDriver) take() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.stmts
	d.on, d.stmts = false, nil
	return out
}

func (d *countingSQLDriver) record(query string) {
	d.mu.Lock()
	if d.on {
		d.stmts = append(d.stmts, strings.Join(strings.Fields(query), " "))
	}
	d.mu.Unlock()
}

func (d *countingSQLDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return &countingSQLConn{Conn: c, d: d}, nil
}

type countingSQLConn struct {
	driver.Conn
	d *countingSQLDriver
}

func (c *countingSQLConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

func (c *countingSQLConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	c.d.record(query)
	return c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, query)
}

func (c *countingSQLConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.d.record(query)
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *countingSQLConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.d.record(query)
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *countingSQLConn) Ping(ctx context.Context) error {
	return c.Conn.(driver.Pinger).Ping(ctx)
}

func (c *countingSQLConn) ResetSession(ctx context.Context) error {
	return c.Conn.(driver.SessionResetter).ResetSession(ctx)
}

func (c *countingSQLConn) IsValid() bool {
	return c.Conn.(driver.Validator).IsValid()
}
