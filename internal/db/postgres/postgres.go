package postgres

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
)

//go:embed ddl.sql
var ddl string

// BatchDefault is the scanner's per-commit write batch on Postgres.
const BatchDefault = 50

func Open(dsn string) (*sql.DB, error) {
	cc, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("postgres dsn: %w", err)
	}
	if err := ensureDatabase(cc); err != nil {
		return nil, err
	}
	connector := stdlib.GetConnector(*cc, stdlib.OptionAfterConnect(func(_ context.Context, conn *pgx.Conn) error {
		if t, ok := conn.TypeMap().TypeForOID(pgtype.TimestamptzOID); ok {
			if c, ok := t.Codec.(*pgtype.TimestamptzCodec); ok {
				c.ScanLocation = time.UTC
			}
		}
		return nil
	}))
	db := sql.OpenDB(&rewritingConnector{base: connector})
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(10)
	db.SetConnMaxLifetime(5 * time.Minute)
	return db, nil
}

func ensureDatabase(cc *pgx.ConnConfig) error {
	if cc.Database == "" || cc.Database == "postgres" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	probe, err := pgx.ConnectConfig(ctx, cc)
	if err == nil {
		_ = probe.Close(ctx)
		return nil
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "3D000" {
		return fmt.Errorf("postgres %q: %w", cc.Database, err)
	}
	admin := *cc
	admin.Database = "postgres"
	ac, err := pgx.ConnectConfig(ctx, &admin)
	if err != nil {
		return fmt.Errorf("postgres %q missing and maintenance db unreachable: %w", cc.Database, err)
	}
	defer func() { _ = ac.Close(ctx) }()
	if _, err := ac.Exec(ctx, `CREATE DATABASE "`+strings.ReplaceAll(cc.Database, `"`, `""`)+`"`); err != nil {
		return fmt.Errorf("postgres create database %q: %w (role needs the CREATEDB privilege)", cc.Database, err)
	}
	return nil
}

// Migrate applies the dialect DDL in one transaction.
func Migrate(db *sql.DB, log *slog.Logger) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("postgres migrate: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for i, stmt := range splitSQL(ddl) {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("postgres ddl[%d]: %w\n%s", i, err, stmt)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("postgres migrate commit: %w", err)
	}
	log.Info("postgres schema up to date")
	return nil
}

func splitSQL(s string) []string {
	var stmts []string
	var b strings.Builder
	inDollar, inQuote, inComment := false, false, false
	for i := 0; i < len(s); i++ {
		if inComment {
			b.WriteByte(s[i])
			if s[i] == '\n' {
				inComment = false
			}
			continue
		}
		if inDollar {
			if s[i] == '$' && i+1 < len(s) && s[i+1] == '$' {
				inDollar = false
				b.WriteString("$$")
				i++
			} else {
				b.WriteByte(s[i])
			}
			continue
		}
		if inQuote {
			b.WriteByte(s[i])
			if s[i] == '\'' {
				inQuote = false
			}
			continue
		}
		switch {
		case s[i] == '$' && i+1 < len(s) && s[i+1] == '$':
			inDollar = true
			b.WriteString("$$")
			i++
		case s[i] == '-' && i+1 < len(s) && s[i+1] == '-':
			inComment = true
			b.WriteByte(s[i])
		case s[i] == '\'':
			inQuote = true
			b.WriteByte(s[i])
		case s[i] == ';':
			stmts = append(stmts, b.String())
			b.Reset()
		default:
			b.WriteByte(s[i])
		}
	}
	if strings.TrimSpace(b.String()) != "" {
		stmts = append(stmts, b.String())
	}
	return stmts
}
