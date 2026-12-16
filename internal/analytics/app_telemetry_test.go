package analytics

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestQueryAppTelemetryAndErrors(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "daily"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "errors"), 0o755); err != nil {
		t.Fatal(err)
	}

	dailyJSON := `{
  "date": "2026-12-16",
  "total": 5,
  "buckets": {
    "android|direct|0.0.1-beta.42|Android 15": {"platform":"android","channel":"direct","version":"0.0.1-beta.42","os":"Android 15","count":3},
    "android|store|0.0.1-beta.42|Android 16": {"platform":"android","channel":"store","version":"0.0.1-beta.42","os":"Android 16","count":2}
  }
}`
	if err := os.WriteFile(filepath.Join(dir, "daily", "2026-12-16.json"), []byte(dailyJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	errJSON := `{
  "code": "GK-7K3M-9P2A",
  "received_at": "2026-12-16T05:00:00Z",
  "platform": "android",
  "channel": "direct",
  "version": "0.0.1-beta.42",
  "os": "Android 15",
  "device_model": "Pixel 9",
  "source": "Coroutine",
  "summary": "NPE in Timetable",
  "detail": "java.lang.NullPointerException\n  at app.goke.Foo.bar(Foo.kt:42)",
  "fatal": false
}`
	if err := os.WriteFile(filepath.Join(dir, "errors", "GK-7K3M-9P2A.json"), []byte(errJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	stats, err := QueryAppTelemetry("mintcal", dir, "2026-12-15", "2026-12-16")
	if err != nil {
		t.Fatalf("QueryAppTelemetry: %v", err)
	}
	if stats.TotalDAU != 5 || stats.LatestDAU != 5 || stats.PeakDAU != 5 || len(stats.Daily) != 2 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if len(stats.Channels) != 2 || stats.Channels[0].Key != "direct" || stats.Channels[0].Count != 3 {
		t.Fatalf("unexpected channels: %+v", stats.Channels)
	}

	list, err := ListAppErrors("mintcal", dir, "7k3m", 10, 0)
	if err != nil {
		t.Fatalf("ListAppErrors: %v", err)
	}
	if list.Total != 1 || list.Rows[0].Code != "GK-7K3M-9P2A" || list.Rows[0].Detail != "" {
		t.Fatalf("unexpected list: %+v", list)
	}

	rec, err := GetAppError(dir, "gk-7k3m-9p2a")
	if err != nil {
		t.Fatalf("GetAppError: %v", err)
	}
	md := FormatAppErrorMarkdown("mintcal", rec)
	if !strings.Contains(md, "# Error Report `GK-7K3M-9P2A`") || !strings.Contains(md, "Foo.kt:42") {
		t.Fatalf("unexpected markdown: %s", md)
	}

	// Path traversal attempt must fail.
	if _, err := GetAppError(dir, "../daily/2026-12-16"); err == nil {
		t.Fatalf("expected error on path traversal")
	}
}

func TestErrorShareStoreLifecycle(t *testing.T) {
	file := filepath.Join(t.TempDir(), "shares.json")
	st := NewErrorShareStore(file)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	st.now = func() time.Time { return now }

	entry, err := st.Create("mintcal", "GK-7K3M-9P2A", 2)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, ok := st.Resolve(entry.Token); !ok {
		t.Fatalf("expected token to resolve")
	}

	// Reload from disk preserves token.
	reloaded := NewErrorShareStore(file)
	reloaded.now = func() time.Time { return now.Add(time.Hour) }
	if _, ok := reloaded.Resolve(entry.Token); !ok {
		t.Fatalf("expected persisted token to resolve")
	}

	// After TTL, token expires.
	reloaded.now = func() time.Time { return now.Add(3 * time.Hour) }
	if _, ok := reloaded.Resolve(entry.Token); ok {
		t.Fatalf("expected expired token to fail")
	}
}
