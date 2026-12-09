package telemetry

import (
	"context"
	"log/slog"
	"regexp"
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
	group    string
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
			collectAttr(attrs, h.group, a)
			return true
		})
		entry := LogEntry{
			Time:    r.Time,
			Level:   r.Level.String(),
			Message: sanitizeValue(r.Message),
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
		collectAttr(copied, h.group, a)
	}
	return &RingHandler{
		next:     h.next.WithAttrs(attrs),
		mu:       h.mu,
		entries:  h.entries,
		capacity: h.capacity,
		base:     copied,
		group:    h.group,
	}
}

func (h *RingHandler) WithGroup(name string) slog.Handler {
	g := name
	if h.group != "" && name != "" {
		g = h.group + "." + name
	}
	return &RingHandler{
		next:     h.next.WithGroup(name),
		mu:       h.mu,
		entries:  h.entries,
		capacity: h.capacity,
		base:     h.base,
		group:    g,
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

func collectAttr(dst map[string]string, prefix string, a slog.Attr) {
	key := a.Key
	if prefix != "" && key != "" {
		key = prefix + "." + key
	}
	v := a.Value.Resolve()
	if v.Kind() == slog.KindGroup {
		for _, sub := range v.Group() {
			collectAttr(dst, key, sub)
		}
		return
	}
	dst[key] = sanitizeAttr(key, v.String())
}

var (
	reBearer = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]+`)
	reEmail  = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
)

func sanitizeAttr(key, val string) string {
	lk := strings.ToLower(key)
	for _, sensitive := range []string{
		"password", "secret", "token", "cookie", "authorization",
		"tax_id", "cpf", "cnpj", "key", "email", "phone", "cellphone",
		"bearer", "jwt", "session", "code",
	} {
		if strings.Contains(lk, sensitive) {
			return "[REDACTED]"
		}
	}
	return sanitizeValue(val)
}

func sanitizeValue(val string) string {
	s := reBearer.ReplaceAllString(val, "${1}[REDACTED]")
	s = reEmail.ReplaceAllString(s, "[REDACTED_EMAIL]")
	runes := []rune(s)
	if len(runes) > 256 {
		return string(runes[:256]) + "..."
	}
	return s
}
