package security

import (
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
)

const maxRateLimitBuckets = 50000

// RateLimiter is a small in-memory token bucket keyed by client IP and route.
// It protects auth and payment endpoints from brute force / abuse. State is per
// process: with multiple replicas each one has its own budget.
type RateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	rate    float64 // tokens added per second
	burst   float64
	now     func() time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

func NewRateLimiter(perMinute, burst int) *RateLimiter {
	if perMinute <= 0 {
		perMinute = 60
	}
	if burst <= 0 {
		burst = perMinute
	}
	l := &RateLimiter{
		buckets: make(map[string]*bucket),
		rate:    float64(perMinute) / 60.0,
		burst:   float64(burst),
		now:     time.Now,
	}
	go l.cleanupLoop()
	return l
}

func (l *RateLimiter) allow(key string) (bool, time.Duration) {
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= maxRateLimitBuckets {
			// Prevent unbounded memory growth under path/IP spray.
			ipKey := key
			if idx := indexByte(key, '|'); idx > 0 {
				ipKey = key[:idx]
			}
			if existing, hasIP := l.buckets[ipKey]; hasIP {
				b = existing
			} else {
				for k := range l.buckets {
					delete(l.buckets, k)
					break
				}
				b = &bucket{tokens: l.burst, last: now}
				l.buckets[ipKey] = b
			}
		} else {
			b = &bucket{tokens: l.burst, last: now}
			l.buckets[key] = b
		}
	}

	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * l.rate
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.last = now
	}

	if b.tokens < 1 {
		wait := time.Duration((1 - b.tokens) / l.rate * float64(time.Second))
		return false, wait
	}
	b.tokens--
	return true, 0
}

func (l *RateLimiter) cleanupLoop() {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for now := range ticker.C {
		cutoff := now.Add(-10 * time.Minute)
		l.mu.Lock()
		for key, b := range l.buckets {
			if b.last.Before(cutoff) {
				delete(l.buckets, key)
			}
		}
		l.mu.Unlock()
	}
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func indexByte(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}

func routeKey(r *http.Request) string {
	if rctx := chi.RouteContext(r.Context()); rctx != nil {
		if pat := rctx.RoutePattern(); pat != "" {
			return pat
		}
	}
	return r.URL.Path
}

// Middleware limits state-changing requests. Safe methods pass through.
func (l *RateLimiter) Middleware(next http.Handler) http.Handler {
	return l.middleware(next, false)
}

// MiddlewareAll limits every method, including safe ones. Use it for pages
// that are cheap to request in bulk and attractive to hammer.
func (l *RateLimiter) MiddlewareAll(next http.Handler) http.Handler {
	return l.middleware(next, true)
}

func (l *RateLimiter) middleware(next http.Handler, includeSafe bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !includeSafe {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
		}

		key := clientIP(r) + "|" + routeKey(r)
		ok, wait := l.allow(key)
		if !ok {
			seconds := int(wait.Seconds())
			if seconds < 1 {
				seconds = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(seconds))
			http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}
