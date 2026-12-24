package dbcomponent

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/gob"
	"errors"
	"io"
	"os/exec"
	"sync"
)

// Open adapts a component process to database/sql without linking its driver.
func Open(path string, config Config, cleanup func() error) *sql.DB {
	config.Protocol = Protocol
	db := sql.OpenDB(&connector{path, config, cleanup})
	db.SetMaxOpenConns(1)
	return db
}

type connector struct {
	path    string
	config  Config
	cleanup func() error
}

type componentDriver struct{}

func (componentDriver) Open(string) (driver.Conn, error) { return nil, errors.ErrUnsupported }
func (*connector) Driver() driver.Driver                 { return componentDriver{} }
func (c *connector) Close() error {
	if c.cleanup != nil {
		return c.cleanup()
	}
	return nil
}

func (c *connector) Connect(ctx context.Context) (driver.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.Command(c.path)
	hideWindow(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = in.Close()
		_ = out.Close()
		return nil, err
	}
	conn := &connection{cmd: cmd, in: in, enc: gob.NewEncoder(in), dec: gob.NewDecoder(out)}
	if _, err := conn.exchange(ctx, c.config); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

type connection struct {
	cmd  *exec.Cmd
	in   io.WriteCloser
	enc  *gob.Encoder
	dec  *gob.Decoder
	once sync.Once
	dead bool
}

func (c *connection) exchange(ctx context.Context, request any) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	if c.dead {
		return Response{}, driver.ErrBadConn
	}
	// If a native query is blocked, terminate its private process. database/sql
	// will replace this connection on the next operation.
	finished := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = c.cmd.Process.Kill(); close(finished) })
	var response Response
	err := c.enc.Encode(request)
	if err == nil {
		err = c.dec.Decode(&response)
	}
	if !stop() {
		<-finished
		c.dead = true
		return Response{}, ctx.Err()
	}
	if err != nil {
		c.dead = true
		return Response{}, errors.New("database component stopped responding")
	}
	if response.Error != "" {
		return response, errors.New(response.Error)
	}
	return response, nil
}

func (c *connection) Close() error {
	c.once.Do(func() { _ = c.in.Close(); _ = c.cmd.Process.Kill(); _ = c.cmd.Wait() })
	return nil
}
func (c *connection) IsValid() bool                             { return !c.dead }
func (c *connection) Begin() (driver.Tx, error)                 { return nil, errors.ErrUnsupported }
func (c *connection) Prepare(query string) (driver.Stmt, error) { return &statement{c, query}, nil }
func (c *connection) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	values := make([]driver.Value, len(args))
	for i, arg := range args {
		if arg.Name != "" {
			return nil, errors.ErrUnsupported
		}
		values[i] = arg.Value
	}
	return c.query(ctx, query, values)
}
func (c *connection) query(ctx context.Context, query string, args []driver.Value) (driver.Rows, error) {
	reply, err := c.exchange(ctx, Request{Action: "query", SQL: query, Args: args})
	if err != nil {
		return nil, err
	}
	return &resultRows{conn: c, ctx: ctx, columns: reply.Columns, types: reply.Types}, nil
}

type statement struct {
	conn  *connection
	query string
}

func (s *statement) Close() error                               { return nil }
func (s *statement) NumInput() int                              { return -1 }
func (s *statement) Exec([]driver.Value) (driver.Result, error) { return nil, errors.ErrUnsupported }
func (s *statement) Query(args []driver.Value) (driver.Rows, error) {
	return s.conn.query(context.Background(), s.query, args)
}
func (s *statement) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return s.conn.QueryContext(ctx, s.query, args)
}

type resultRows struct {
	conn           *connection
	ctx            context.Context
	columns, types []string
	batch          [][]driver.Value
	done           bool
}

func (r *resultRows) Columns() []string                       { return r.columns }
func (r *resultRows) ColumnTypeDatabaseTypeName(i int) string { return r.types[i] }
func (r *resultRows) Close() error {
	if r.done || r.conn.dead {
		return nil
	}
	r.done = true
	if r.ctx.Err() != nil {
		r.conn.dead = true
		_ = r.conn.cmd.Process.Kill()
		return nil
	}
	_, err := r.conn.exchange(r.ctx, Request{Action: "close"})
	return err
}
func (r *resultRows) Next(dest []driver.Value) error {
	if len(r.batch) == 0 && !r.done {
		reply, err := r.conn.exchange(r.ctx, Request{Action: "next"})
		if err != nil {
			return err
		}
		r.batch, r.done = reply.Rows, reply.Done
	}
	if len(r.batch) == 0 {
		return io.EOF
	}
	copy(dest, r.batch[0])
	r.batch = r.batch[1:]
	return nil
}
