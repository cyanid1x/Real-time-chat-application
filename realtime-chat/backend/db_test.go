package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConnectDBAndHealth(t *testing.T) {
	db, err := connectDB()
	if err != nil {
		t.Fatalf("connectDB() failed: %v", err)
	}
	defer db.Close()

	var currentDB string
	if err := db.QueryRow("SELECT current_database()").Scan(&currentDB); err != nil {
		t.Fatalf("query current_database() failed: %v", err)
	}
	if currentDB != "chat_db" {
		t.Fatalf("expected database chat_db, got %q", currentDB)
	}

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	healthHandler(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"database":"connected"`) {
		t.Fatalf("unexpected health body: %s", rec.Body.String())
	}
}
