package telemetry

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"
)

type LogEntry struct {
	Time    time.Time         `json:"time"`
	Level   string            `json:"level"`
	Message string            `json:"message"`
	Attrs   map[string]string `json:"attrs,omitempty"`
}

// RingHandler wraps a slog.Handler and keeps the most recent WARN/ERROR logs in
// memory for inspection from the Tailscale-only admin panel.
type RingHandler struct {
	next     slog.Handler
	mu       *sync.Mutex
	entries  *[]LogEntry
	capacity int
	base     map[string]string
}

func NewRingHandler(next slog.Handler, capacity int) *RingHandler {
	if capacity <= 0 {
		capacity = 200
	}
	buf := make([]LogEntry, 0, capacity)
	return &RingHandler{
		next:     next,
		mu:       &sync.Mutex{},
		entries:  &buf,
		capacity: capacity,
	}
}

func (h *RingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *RingHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn {
		attrs := make(map[string]string, len(h.base)+r.NumAttrs())
		for k, v := range h.base {
			attrs[k] = v
		}
		r.Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = sanitizeAttr(a.Key, a.Value.String())
			return true
		})
		entry := LogEntry{
			Time:    r.Time,
			Level:   r.Level.String(),
			Message: r.Message,
			Attrs:   attrs,
		}
		h.mu.Lock()
		if len(*h.entries) >= h.capacity {
			copy(*h.entries, (*h.entries)[1:])
			(*h.entries)[len(*h.entries)-1] = entry
		} else {
			*h.entries = append(*h.entries, entry)
		}
		h.mu.Unlock()
	}
	return h.next.Handle(ctx, r)
}

func (h *RingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	copied := make(map[string]string, len(h.base)+len(attrs))
	for k, v := range h.base {
		copied[k] = v
	}
	for _, a := range attrs {
		copied[a.Key] = sanitizeAttr(a.Key, a.Value.String())
	}
	return &RingHandler{
		next:     h.next.WithAttrs(attrs),
		mu:       h.mu,
		entries:  h.entries,
		capacity: h.capacity,
		base:     copied,
	}
}

func (h *RingHandler) WithGroup(name string) slog.Handler {
	return &RingHandler{
		next:     h.next.WithGroup(name),
		mu:       h.mu,
		entries:  h.entries,
		capacity: h.capacity,
		base:     h.base,
	}
}

func (h *RingHandler) Recent(limit int) []LogEntry {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := len(*h.entries)
	if limit <= 0 || limit > n {
		limit = n
	}
	out := make([]LogEntry, 0, limit)
	for i := n - 1; i >= n-limit; i-- {
		out = append(out, (*h.entries)[i])
	}
	return out
}

func sanitizeAttr(key, val string) string {
	lk := strings.ToLower(key)
	for _, sensitive := range []string{"password", "secret", "token", "cookie", "authorization", "tax_id", "cpf", "key"} {
		if strings.Contains(lk, sensitive) {
			return "[REDACTED]"
		}
	}
	if len(val) > 256 {
		return val[:256] + "..."
	}
	return val
}
