package dbsocket

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"time"
)

const Path = "/run/meow-db.sock"

func Open(path string) *sql.DB {
	db := sql.OpenDB(connector{path: path})
	db.SetMaxOpenConns(1)
	return db
}

type connector struct{ path string }

func (c connector) Connect(ctx context.Context) (driver.Conn, error) {
	dialer := net.Dialer{Timeout: queryTimeout}
	conn, err := dialer.DialContext(ctx, "unix", c.path)
	if err != nil {
		return nil, err
	}
	return &client{Conn: conn}, nil
}

func (c connector) Driver() driver.Driver { return c }

func (c connector) Open(_ string) (driver.Conn, error) {
	return c.Connect(context.Background())
}

type client struct {
	net.Conn
	failed bool
}

func (c *client) IsValid() bool { return !c.failed }

func (c *client) call(ctx context.Context, req request) (response, error) {
	var reply response
	if c.failed {
		return reply, driver.ErrBadConn
	}
	if err := ctx.Err(); err != nil {
		return reply, err
	}
	deadline := time.Now().Add(queryTimeout + 5*time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = c.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { c.Conn.Close() })
	defer stop()
	err := writeFrame(c, req, maxRequest)
	if err == nil {
		err = readFrame(c, &reply, maxResponse)
	}
	if err != nil {
		// The statement may already have run. Mark the connection stale
		// without asking database/sql to replay this operation.
		c.failed = true
		c.Conn.Close()
		if ctx.Err() != nil {
			return reply, ctx.Err()
		}
		return reply, err
	}
	if reply.Error != "" {
		return reply, errors.New(reply.Error)
	}
	return reply, nil
}

func (c *client) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("use parameterized database queries over the panel socket")
}

func (c *client) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *client) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if opts.Isolation != driver.IsolationLevel(sql.LevelDefault) || opts.ReadOnly {
		return nil, errors.New("unsupported panel transaction options")
	}
	if _, err := c.call(ctx, request{Op: "begin"}); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *client) Commit() error {
	return c.end("commit")
}

func (c *client) Rollback() error {
	return c.end("rollback")
}

func (c *client) end(op string) error {
	_, err := c.call(context.Background(), request{Op: op})
	if err != nil {
		c.failed = true
		c.Conn.Close()
	}
	return err
}

func makeRequest(op, query string, args []driver.NamedValue) (request, error) {
	req := request{Op: op, SQL: query, Args: make([]argument, len(args))}
	for i, arg := range args {
		v, err := encodeValue(arg.Value)
		if err != nil {
			return request{}, err
		}
		req.Args[i] = argument{Name: arg.Name, Value: v}
	}
	return req, nil
}

func (c *client) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	req, err := makeRequest("exec", query, args)
	if err != nil {
		return nil, err
	}
	reply, err := c.call(ctx, req)
	return result{reply.Inserted, reply.Affected}, err
}

func (c *client) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	req, err := makeRequest("query", query, args)
	if err != nil {
		return nil, err
	}
	reply, err := c.call(ctx, req)
	if err != nil {
		return nil, err
	}
	return &rows{columns: reply.Columns, values: reply.Rows}, nil
}

type result struct{ inserted, affected int64 }

func (r result) LastInsertId() (int64, error) { return r.inserted, nil }
func (r result) RowsAffected() (int64, error) { return r.affected, nil }

type rows struct {
	columns []string
	values  [][]value
}

func (r *rows) Columns() []string { return r.columns }
func (r *rows) Close() error      { r.values = nil; return nil }

func (r *rows) Next(dst []driver.Value) error {
	if len(r.values) == 0 {
		return io.EOF
	}
	row := r.values[0]
	if len(dst) != len(row) {
		return errors.New("invalid database row")
	}
	for i, cell := range row {
		v, err := cell.decode()
		if err != nil {
			return err
		}
		dst[i] = v
	}
	r.values[0] = nil
	r.values = r.values[1:]
	return nil
}
