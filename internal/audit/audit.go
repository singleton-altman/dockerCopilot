package audit

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/onlyLTY/dockerCopilot/internal/eventbus"
	"github.com/zeromicro/go-zero/core/logx"
)

const historyLimit = 500

type Entry struct {
	ID         string    `json:"id"`
	Time       time.Time `json:"time"`
	Actor      string    `json:"actor"`
	Source     string    `json:"source"`
	Action     string    `json:"action"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	StatusCode int       `json:"statusCode"`
	DurationMS int64     `json:"durationMs"`
}

type Store struct {
	mu        sync.RWMutex
	path      string
	entries   []Entry
	loaded    bool
	publisher *eventbus.Bus
}

func NewStore(path string) *Store {
	return &Store{path: path}
}

func (s *Store) SetPublisher(bus *eventbus.Bus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.publisher = bus
}

func (s *Store) Record(entry Entry) {
	if entry.ID == "" {
		entry.ID = uuid.NewString()
	}
	if entry.Time.IsZero() {
		entry.Time = time.Now().UTC()
	}

	s.mu.Lock()
	s.ensureLoadedLocked()
	s.entries = append(s.entries, entry)
	if len(s.entries) > historyLimit {
		s.entries = s.entries[len(s.entries)-historyLimit:]
	}
	entries := append([]Entry(nil), s.entries...)
	s.mu.Unlock()

	s.persist(entries)
	if s.publisher != nil {
		s.publisher.Publish("audit", entry)
	}
}

func (s *Store) List(limit int) []Entry {
	if limit < 1 || limit > historyLimit {
		limit = 100
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.ensureLoadedLocked()
	out := make([]Entry, 0, limit)
	for i := len(s.entries) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, s.entries[i])
	}
	return out
}

func (s *Store) ensureLoadedLocked() {
	if s.loaded || s.path == "" {
		s.loaded = true
		return
	}
	s.loaded = true
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var entries []Entry
	if json.Unmarshal(data, &entries) != nil {
		return
	}
	if len(entries) > historyLimit {
		entries = entries[len(entries)-historyLimit:]
	}
	s.entries = entries
}

func (s *Store) persist(entries []Entry) {
	if s.path == "" {
		return
	}
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		logx.Errorf("audit: marshal failed: %v", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		logx.Errorf("audit: mkdir failed: %v", err)
		return
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		logx.Errorf("audit: write failed: %v", err)
		return
	}
	if err := os.Rename(tmp, s.path); err != nil {
		logx.Errorf("audit: rename failed: %v", err)
	}
}

type responseWriter struct {
	http.ResponseWriter
	statusCode int
}

func (w *responseWriter) WriteHeader(statusCode int) {
	w.statusCode = statusCode
	w.ResponseWriter.WriteHeader(statusCode)
}

func Middleware(store *Store) func(next http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !shouldAudit(r) {
				next.ServeHTTP(w, r)
				return
			}

			started := time.Now()
			recorder := &responseWriter{ResponseWriter: w, statusCode: http.StatusOK}
			next.ServeHTTP(recorder, r)
			store.Record(Entry{
				Time:       started.UTC(),
				Actor:      actor(r, recorder.statusCode),
				Source:     source(r),
				Action:     action(r),
				Method:     r.Method,
				Path:       r.URL.Path,
				StatusCode: recorder.statusCode,
				DurationMS: time.Since(started).Milliseconds(),
			})
		})
	}
}

func shouldAudit(r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
		return false
	}
	if r.URL.Path == "/api/auth" {
		return false
	}
	return r.URL.Path == "/mcp" || strings.HasPrefix(r.URL.Path+"/", "/api/")
}

// actor 判定请求来源身份：无凭证或被 401 拒绝都记为 unauthenticated，
// 避免伪造凭证的请求被计入 local-admin。
func actor(r *http.Request, statusCode int) string {
	if r.Header.Get("Authorization") == "" || statusCode == http.StatusUnauthorized {
		return "unauthenticated"
	}
	if r.URL.Path == "/mcp" {
		return "mcp-client"
	}
	return "local-admin"
}

func source(r *http.Request) string {
	if r.URL.Path == "/mcp" {
		return "mcp"
	}
	return "api"
}

func action(r *http.Request) string {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) > 0 && parts[0] == "api" {
		parts = parts[1:]
	}
	if len(parts) == 0 || parts[0] == "" {
		return strings.ToLower(r.Method)
	}
	return parts[0] + "." + strings.ToLower(r.Method)
}
