package main

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMemoryDatabasesAreIsolatedAndEnforceForeignKeys(t *testing.T) {
	first, err := openDatabase(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := openDatabase(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	for _, db := range []*sql.DB{first, second} {
		var enabled int
		if err := db.QueryRow("PRAGMA foreign_keys").Scan(&enabled); err != nil || enabled != 1 {
			t.Fatalf("foreign_keys=%d, err=%v", enabled, err)
		}
	}
	if _, err := first.Exec("INSERT INTO users(email,name,password_hash) VALUES('first@example.com','First','hash')"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := second.QueryRow("SELECT COUNT(*) FROM users").Scan(&count); err != nil || count != 0 {
		t.Fatalf("second database user count=%d, err=%v", count, err)
	}
	if _, err := first.Exec("INSERT INTO project_members(project_id,user_id,role) VALUES(999,999,'viewer')"); err == nil {
		t.Fatal("in-memory database accepted invalid foreign keys")
	}
}

func TestReadinessRequiresDatabase(t *testing.T) {
	db, err := openDatabase(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	handler := readinessHandler(db)
	ready := httptest.NewRecorder()
	handler.ServeHTTP(ready, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if ready.Code != http.StatusOK {
		t.Fatalf("ready status=%d body=%s", ready.Code, ready.Body.String())
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	notReady := httptest.NewRecorder()
	handler.ServeHTTP(notReady, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if notReady.Code != http.StatusServiceUnavailable {
		t.Fatalf("closed database status=%d body=%s", notReady.Code, notReady.Body.String())
	}
}
