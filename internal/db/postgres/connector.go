package postgres

import (
	"context"
	"database/sql/driver"
	"fmt"
	"strconv"
)

type rewritingConnector struct{ base driver.Connector }

func (c *rewritingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.base.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &rewritingConn{conn: conn}, nil
}

func (c *rewritingConnector) Driver() driver.Driver { return c.base.Driver() }

type rewritingConn struct{ conn driver.Conn }

func (c *rewritingConn) prepare(ctx context.Context, query string) (driver.Stmt, error) {
	u, err := translateUpsert(query)
	if err != nil {
		return nil, err
	}
	q := rewrite(u)
	special := isScanInsert(q)
	if special {
		q += " RETURNING id"
	}
	var st driver.Stmt
	if p, ok := c.conn.(driver.ConnPrepareContext); ok {
		st, err = p.PrepareContext(ctx, q)
	} else {
		st, err = c.conn.Prepare(q)
	}
	if err != nil {
		return nil, err
	}
	return &rewritingStmt{stmt: st, special: special}, nil
}

func (c *rewritingConn) Prepare(query string) (driver.Stmt, error) {
	return c.prepare(context.Background(), query)
}

func (c *rewritingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.prepare(ctx, query)
}

func (c *rewritingConn) Close() error { return c.conn.Close() }

func (c *rewritingConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *rewritingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	b, ok := c.conn.(driver.ConnBeginTx)
	if !ok {
		return nil, fmt.Errorf("pgx conn: ConnBeginTx unavailable")
	}
	return b.BeginTx(ctx, opts)
}

func (c *rewritingConn) Ping(ctx context.Context) error {
	if p, ok := c.conn.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *rewritingConn) ResetSession(ctx context.Context) error {
	if sr, ok := c.conn.(driver.SessionResetter); ok {
		return sr.ResetSession(ctx)
	}
	return nil
}

func (c *rewritingConn) IsValid() bool {
	if v, ok := c.conn.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

var (
	_ driver.SessionResetter = (*rewritingConn)(nil)
	_ driver.Validator       = (*rewritingConn)(nil)
)

func (c *rewritingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	u, err := translateUpsert(query)
	if err != nil {
		return nil, err
	}
	q := rewrite(u)
	if isScanInsert(q) {
		q += " RETURNING id"
		rows, err := c.conn.(driver.QueryerContext).QueryContext(ctx, q, args)
		if err != nil {
			return nil, err
		}
		id, err := readSingleID(rows)
		if cerr := rows.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, err
		}
		return &idResult{id: id}, nil
	}
	return c.conn.(driver.ExecerContext).ExecContext(ctx, q, args)
}

func (c *rewritingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	u, err := translateUpsert(query)
	if err != nil {
		return nil, err
	}
	return c.conn.(driver.QueryerContext).QueryContext(ctx, rewrite(u), args)
}

type rewritingStmt struct {
	stmt    driver.Stmt
	special bool
}

func (s *rewritingStmt) Close() error  { return s.stmt.Close() }
func (s *rewritingStmt) NumInput() int { return s.stmt.NumInput() }

func toNamed(vs []driver.Value) []driver.NamedValue {
	out := make([]driver.NamedValue, len(vs))
	for i, v := range vs {
		out[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return out
}

func (s *rewritingStmt) queryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	q, ok := s.stmt.(driver.StmtQueryContext)
	if !ok {
		return nil, fmt.Errorf("pgx stmt: QueryContext unavailable")
	}
	return q.QueryContext(ctx, args)
}

func (s *rewritingStmt) Exec(args []driver.Value) (driver.Result, error) {
	return s.ExecContext(context.Background(), toNamed(args))
}

func (s *rewritingStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	if !s.special {
		if e, ok := s.stmt.(driver.StmtExecContext); ok {
			return e.ExecContext(ctx, args)
		}
	}
	rows, err := s.queryContext(ctx, args)
	if err != nil {
		return nil, err
	}
	id, err := readSingleID(rows)
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	return &idResult{id: id}, nil
}

func (s *rewritingStmt) Query(args []driver.Value) (driver.Rows, error) {
	return s.QueryContext(context.Background(), toNamed(args))
}

func (s *rewritingStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return s.queryContext(ctx, args)
}

type idResult struct{ id int64 }

func (r *idResult) LastInsertId() (int64, error) { return r.id, nil }
func (r *idResult) RowsAffected() (int64, error) { return 1, nil }

func readSingleID(rows driver.Rows) (int64, error) {
	buf := make([]driver.Value, 1)
	if err := rows.Next(buf); err != nil {
		return 0, fmt.Errorf("no id row: %w", err)
	}
	switch v := buf[0].(type) {
	case int64:
		return v, nil
	case int32:
		return int64(v), nil
	default:
		id, err := strconv.ParseInt(fmt.Sprint(v), 10, 64)
		return id, err
	}
}
