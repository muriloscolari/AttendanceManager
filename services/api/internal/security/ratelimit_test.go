package security

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestRateLimiterBlocksAfterBurst(t *testing.T) {
	l := NewRateLimiter(60, 2)
	l.now = func() time.Time { return time.Unix(0, 0) }

	if ok, _ := l.allow("ip|/auth/login"); !ok {
		t.Fatal("first request should pass")
	}
	if ok, _ := l.allow("ip|/auth/login"); !ok {
		t.Fatal("second request should pass")
	}
	ok, wait := l.allow("ip|/auth/login")
	if ok {
		t.Fatal("third request should be blocked")
	}
	if wait <= 0 {
		t.Fatal("expected a positive retry delay")
	}
}

func TestRateLimiterRefills(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewRateLimiter(60, 1)
	l.now = func() time.Time { return now }

	if ok, _ := l.allow("ip|route"); !ok {
		t.Fatal("first request should pass")
	}
	if ok, _ := l.allow("ip|route"); ok {
		t.Fatal("second request should be blocked")
	}
	now = now.Add(2 * time.Second) // 2 tokens at 60/min
	if ok, _ := l.allow("ip|route"); !ok {
		t.Fatal("request should pass after refill")
	}
}

func TestRateLimiterMiddlewareOnlyLimitsWrites(t *testing.T) {
	l := NewRateLimiter(60, 1)
	handler := l.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	for i := 0; i < 5; i++ {
		req := httptest.NewRequest(http.MethodGet, "/auth/login", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET should never be limited, got %d", rec.Code)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
	req.RemoteAddr = "10.0.0.1:1234"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("first POST should pass, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second POST should be limited, got %d", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("expected Retry-After header")
	}
}

func TestRateLimiterMiddlewareAllLimitsReads(t *testing.T) {
	l := NewRateLimiter(60, 1)
	handler := l.MiddlewareAll(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/scanner", nil)
	req.RemoteAddr = "10.0.0.9:1234"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("first GET should pass, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second GET should be limited, got %d", rec.Code)
	}
}

func TestRateLimiterSeparatesKeys(t *testing.T) {
	l := NewRateLimiter(60, 1)
	if ok, _ := l.allow("a|/x"); !ok {
		t.Fatal("a should pass")
	}
	if ok, _ := l.allow("b|/x"); !ok {
		t.Fatal("b should pass independently")
	}
}

func TestRateLimiterUsesChiRoutePattern(t *testing.T) {
	l := NewRateLimiter(60, 1)
	r := chi.NewRouter()
	r.With(l.Middleware).Post("/buy_ticket/party/{partyID}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	req1 := httptest.NewRequest(http.MethodPost, "/buy_ticket/party/1", nil)
	req1.RemoteAddr = "10.0.0.2:1234"
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first request should pass, got %d", rec1.Code)
	}

	req2 := httptest.NewRequest(http.MethodPost, "/buy_ticket/party/001", nil)
	req2.RemoteAddr = "10.0.0.2:1234"
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("variant path for same route pattern should be rate limited, got %d", rec2.Code)
	}
}
