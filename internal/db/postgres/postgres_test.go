package postgres

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestOpenAutoCreatesDatabase(t *testing.T) {
	dsn := os.Getenv("ONZOKU_PARITY_PG_DSN")
	if dsn == "" {
		t.Skip("ONZOKU_PARITY_PG_DSN unset")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cc, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	admin := *cc
	admin.Database = "postgres"
	ac, err := pgx.ConnectConfig(ctx, &admin)
	if err != nil {
		t.Fatalf("maintenance connect: %v", err)
	}
	defer func() { _ = ac.Close(ctx) }()

	name := "onzoku_autocreate_test"
	if _, err := ac.Exec(ctx, `DROP DATABASE IF EXISTS `+name); err != nil {
		t.Fatalf("drop stale db: %v", err)
	}

	targetDSN := strings.Replace(dsn, "/"+cc.Database, "/"+name, 1)

	db, err := Open(targetDSN)
	if err != nil {
		t.Fatalf("open (missing db): %v", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Ping(); err != nil {
		t.Fatalf("ping after auto-create: %v", err)
	}
	_ = db.Close()

	db2, err := Open(targetDSN)
	if err != nil {
		t.Fatalf("open (existing db): %v", err)
	}
	defer func() { _ = db2.Close() }()
	if err := db2.Ping(); err != nil {
		t.Fatalf("ping existing db: %v", err)
	}
	_ = db2.Close()

	if _, err := ac.Exec(ctx, `DROP DATABASE `+name); err != nil {
		t.Fatalf("drop test db: %v", err)
	}
}

func TestSplitSQLSeparatorScoping(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{
			name: "plain top-level split",
			in:   "create table a(x int);\ncreate table b(y int);",
			want: []string{"create table a(x int)", "\ncreate table b(y int)"},
		},
		{
			name: "semicolon inside dollar body",
			in:   "create function f() returns int as $$ begin return 1; end; $$ language plpgsql;",
			want: []string{"create function f() returns int as $$ begin return 1; end; $$ language plpgsql"},
		},
		{
			name: "semicolon inside single-quoted string",
			in:   `alter table t add column c text default 'a;b';`,
			want: []string{"alter table t add column c text default 'a;b'"},
		},
		{
			name: "semicolon inside line comment",
			in:   "-- note (real-source only; see spec)\nalter table t add column c int;",
			want: []string{"-- note (real-source only; see spec)\nalter table t add column c int"},
		},
		{
			name: "comment ending before next statement",
			in:   "-- a; comment\nselect 1;\n-- b; comment\nselect 2;",
			want: []string{"-- a; comment\nselect 1", "\n-- b; comment\nselect 2"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := splitSQL(c.in)
			if len(got) != len(c.want) {
				t.Fatalf("split count = %d, want %d\ngot: %#v", len(got), len(c.want), got)
			}
			for i := range c.want {
				if got[i] != c.want[i] {
					t.Fatalf("stmt %d = %q, want %q", i, got[i], c.want[i])
				}
			}
		})
	}
}
