package store

import (
	"context"
	"testing"

	"realtime-chat/backend/internal/config"
)

func TestOpenAndMigrateTestDB(t *testing.T) {
	dsn, err := config.TestDatabaseURL()
	if err != nil {
		t.Fatalf("TestDatabaseURL() failed: %v", err)
	}

	ctx := context.Background()
	db, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("Open() failed: %v", err)
	}
	defer db.Close()

	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("Migrate() failed: %v", err)
	}

	var currentDB string
	if err := db.QueryRowContext(ctx, "SELECT current_database()").Scan(&currentDB); err != nil {
		t.Fatalf("query current_database() failed: %v", err)
	}
	if currentDB != "chat_test" {
		t.Fatalf("expected database chat_test, got %q", currentDB)
	}

	for _, tbl := range []string{"goose_db_version", "users", "conversations", "conversation_members", "messages"} {
		var exists bool
		if err := db.QueryRowContext(
			ctx,
			`SELECT EXISTS (
				SELECT 1 FROM information_schema.tables
				WHERE table_schema = 'public' AND table_name = $1
			)`,
			tbl,
		).Scan(&exists); err != nil {
			t.Fatalf("check table %s failed: %v", tbl, err)
		}
		if !exists {
			t.Fatalf("expected table %q to exist in chat_test after goose migration", tbl)
		}
	}

	// Confirm 00002_reliability.sql columns exist
	expectedCols := [][2]string{
		{"conversations", "last_seq"},
		{"messages", "seq"},
		{"messages", "client_msg_id"},
		{"conversation_members", "last_delivered_seq"},
		{"conversation_members", "last_read_seq"},
	}
	for _, tc := range expectedCols {
		var colExists bool
		if err := db.QueryRowContext(
			ctx,
			`SELECT EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2
			)`,
			tc[0], tc[1],
		).Scan(&colExists); err != nil || !colExists {
			t.Fatalf("expected column %s.%s from 00002_reliability.sql (exists=%v, err=%v)", tc[0], tc[1], colExists, err)
		}
	}
}
