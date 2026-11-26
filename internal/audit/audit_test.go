package audit

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestMiddlewareAuditsMutationsOnly(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "audit.json"))
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})
	handler := Middleware(store)(next)

	get := httptest.NewRecorder()
	handler.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/api/containers", nil))
	if len(store.List(10)) != 0 {
		t.Fatal("read-only request must not be audited")
	}

	post := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/container/web/restart", nil)
	request.Header.Set("Authorization", "Bearer jwt")
	handler.ServeHTTP(post, request)
	entries := store.List(10)
	if len(entries) != 1 {
		t.Fatalf("entries: %d", len(entries))
	}
	if entries[0].Actor != "local-admin" || entries[0].Action != "container.post" {
		t.Fatalf("entry: %+v", entries[0])
	}
	if entries[0].StatusCode != http.StatusAccepted {
		t.Fatalf("status: %d", entries[0].StatusCode)
	}
}

func TestStorePersistsAndListIsNewestFirst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.json")
	store := NewStore(path)
	store.Record(Entry{Action: "first"})
	store.Record(Entry{Action: "second"})

	reloaded := NewStore(path)
	entries := reloaded.List(10)
	if len(entries) != 2 || entries[0].Action != "second" || entries[1].Action != "first" {
		t.Fatalf("entries: %+v", entries)
	}
	data, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Fatal("empty json")
	}
}
