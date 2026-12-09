package telemetry

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

type mockStore struct {
	mu       sync.Mutex
	counts   map[DayPath]int64
	visitors map[DayVisitor]struct{}
}

func (m *mockStore) RecordTrafficBatch(_ context.Context, counts map[DayPath]int64, visitors []DayVisitor) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.counts == nil {
		m.counts = make(map[DayPath]int64)
	}
	if m.visitors == nil {
		m.visitors = make(map[DayVisitor]struct{})
	}
	for k, v := range counts {
		m.counts[k] += v
	}
	for _, v := range visitors {
		m.visitors[v] = struct{}{}
	}
	return nil
}

func TestIsBotAndPrefetchFiltering(t *testing.T) {
	if !IsBotUserAgent("") || !IsBotUserAgent("curl/8.5.0") || !IsBotUserAgent("Mozilla/5.0 (compatible; Googlebot/2.1)") {
		t.Fatal("expected empty/curl/bot user agents to be classified as bots")
	}
	if IsBotUserAgent("Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/130.0.0.0 Safari/537.36") {
		t.Fatal("expected normal browser UA not to be classified as bot")
	}

	browserUA := "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/130.0.0.0 Safari/537.36"
	reqStatic := httptest.NewRequest(http.MethodGet, "/static/css/hallmark.css", nil)
	reqStatic.Header.Set("User-Agent", browserUA)
	if ShouldTrackRequest(reqStatic) {
		t.Fatal("expected static asset not to be tracked")
	}

	reqPolling := httptest.NewRequest(http.MethodGet, "/payment/check_status/tok123", nil)
	reqPolling.Header.Set("User-Agent", browserUA)
	if ShouldTrackRequest(reqPolling) {
		t.Fatal("expected polling endpoint not to be tracked")
	}

	reqPrefetch := httptest.NewRequest(http.MethodGet, "/", nil)
	reqPrefetch.Header.Set("User-Agent", browserUA)
	reqPrefetch.Header.Set("Sec-Purpose", "prefetch")
	if ShouldTrackRequest(reqPrefetch) {
		t.Fatal("expected prefetch request not to be tracked")
	}

	reqReal := httptest.NewRequest(http.MethodGet, "/p/abc123", nil)
	reqReal.Header.Set("User-Agent", browserUA)
	if !ShouldTrackRequest(reqReal) {
		t.Fatal("expected real page request to be tracked")
	}
}

func TestDailyVisitorHashRotatesByDay(t *testing.T) {
	salt := []byte("secret-salt")
	h1 := DailyVisitorHash("2026-12-08", "203.0.113.10", "Mozilla/5.0", salt)
	h2 := DailyVisitorHash("2026-12-08", "203.0.113.10", "Mozilla/5.0", salt)
	h3 := DailyVisitorHash("2026-12-09", "203.0.113.10", "Mozilla/5.0", salt)
	if h1 != h2 {
		t.Fatal("expected deterministic hash within same day")
	}
	if h1 == h3 {
		t.Fatal("expected visitor hash to rotate across days")
	}
	if len(h1) != 32 {
		t.Fatalf("expected 32 hex chars, got %d", len(h1))
	}
}

func TestCollectorMiddlewareAndShutdownFlush(t *testing.T) {
	store := &mockStore{}
	col := NewCollector(store, "test-secret", nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		col.Run(ctx)
		close(done)
	}()

	h := col.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/p/my-party", nil)
	req.RemoteAddr = "198.51.100.7:54321"
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Safari/605.1.15")
	h.ServeHTTP(httptest.NewRecorder(), req)
	h.ServeHTTP(httptest.NewRecorder(), req)

	cancel()
	<-done

	store.mu.Lock()
	defer store.mu.Unlock()
	var totalViews int64
	for k, v := range store.counts {
		if k.PathGroup == "event_public" {
			totalViews += v
		}
	}
	if totalViews != 2 {
		t.Fatalf("expected 2 page views, got %d", totalViews)
	}
	if len(store.visitors) != 1 {
		t.Fatalf("expected 1 unique visitor, got %d", len(store.visitors))
	}
}

func TestRingHandlerCapturesAndRedacts(t *testing.T) {
	ring := NewRingHandler(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelInfo}), 5)
	logger := slog.New(ring)
	logger.Info("ignored info")
	logger.Warn("warn msg", "password", "super-secret", "party_id", 42)
	logger.Error("err msg", "token", "abc")

	recent := ring.Recent(10)
	if len(recent) != 2 {
		t.Fatalf("expected 2 warn/error entries, got %d", len(recent))
	}
	if recent[0].Message != "err msg" || recent[0].Attrs["token"] != "[REDACTED]" {
		t.Fatalf("unexpected newest entry: %+v", recent[0])
	}
	if recent[1].Message != "warn msg" || recent[1].Attrs["password"] != "[REDACTED]" || recent[1].Attrs["party_id"] != "42" {
		t.Fatalf("unexpected warn entry: %+v", recent[1])
	}
}
