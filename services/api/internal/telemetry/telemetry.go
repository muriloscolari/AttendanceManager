package telemetry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

type DayPath struct {
	Day       string
	PathGroup string
}

type DayVisitor struct {
	Day         string
	VisitorHash string
}

type Store interface {
	RecordTrafficBatch(ctx context.Context, counts map[DayPath]int64, visitors []DayVisitor) error
}

type trafficEvent struct {
	day         string
	pathGroup   string
	visitorHash string
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

type Collector struct {
	store   Store
	salt    []byte
	loc     *time.Location
	events  chan trafficEvent
	dropped atomic.Int64
	flushed atomic.Int64
}

func NewCollector(store Store, secretKey string, loc *time.Location) *Collector {
	if loc == nil {
		loc = time.UTC
	}
	h := sha256.Sum256([]byte("entriq-telemetry-v1:" + secretKey))
	return &Collector{
		store:  store,
		salt:   h[:],
		loc:    loc,
		events: make(chan trafficEvent, 4096),
	}
}

func (c *Collector) Stats() (queued int, flushed int64, dropped int64) {
	return len(c.events), c.flushed.Load(), c.dropped.Load()
}

func (c *Collector) Run(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	batch := make([]trafficEvent, 0, 256)
	flush := func() {
		if len(batch) == 0 || c.store == nil {
			batch = batch[:0]
			return
		}
		counts := make(map[DayPath]int64, len(batch))
		seenVisitors := make(map[DayVisitor]struct{}, len(batch))
		for _, ev := range batch {
			counts[DayPath{Day: ev.day, PathGroup: ev.pathGroup}]++
			seenVisitors[DayVisitor{Day: ev.day, VisitorHash: ev.visitorHash}] = struct{}{}
		}
		visitors := make([]DayVisitor, 0, len(seenVisitors))
		for v := range seenVisitors {
			visitors = append(visitors, v)
		}
		fCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := c.store.RecordTrafficBatch(fCtx, counts, visitors); err != nil {
			slog.Warn("telemetry flush failed", "error", err, "events", len(batch))
		} else {
			c.flushed.Add(int64(len(batch)))
		}
		cancel()
		batch = batch[:0]
	}

	for {
		select {
		case <-ctx.Done():
			for {
				select {
				case ev := <-c.events:
					batch = append(batch, ev)
				default:
					flush()
					return
				}
			}
		case ev := <-c.events:
			batch = append(batch, ev)
			if len(batch) >= 250 {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

func (c *Collector) Middleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || !ShouldTrackRequest(r) {
				next.ServeHTTP(w, r)
				return
			}
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(rec, r)
			if rec.status < 200 || rec.status >= 400 {
				return
			}
			now := time.Now().In(c.loc)
			day := now.Format("2006-01-02")
			ev := trafficEvent{
				day:         day,
				pathGroup:   ClassifyPathGroup(r.URL.Path),
				visitorHash: DailyVisitorHash(day, clientIP(r.RemoteAddr), r.UserAgent(), c.salt),
			}
			select {
			case c.events <- ev:
			default:
				c.dropped.Add(1)
			}
		})
	}
}

func ShouldTrackRequest(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	if isPrefetch(r) || IsBotUserAgent(r.UserAgent()) {
		return false
	}
	p := strings.ToLower(r.URL.Path)
	excludedPrefixes := []string{
		"/static/",
		"/persistent/",
		"/healthz",
		"/readyz",
		"/favicon",
		"/robots.txt",
		"/sitemap",
		"/webhooks/",
		"/api/",
		"/party/api/",
		"/party/qr/",
		"/payment/check_",
		"/auth/email_availability",
	}
	for _, pref := range excludedPrefixes {
		if strings.HasPrefix(p, pref) {
			return false
		}
	}
	for _, ext := range []string{".css", ".js", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".ico", ".woff", ".woff2", ".map", ".webp"} {
		if strings.HasSuffix(p, ext) {
			return false
		}
	}
	return true
}

func isPrefetch(r *http.Request) bool {
	for _, h := range []string{"Purpose", "Sec-Purpose", "X-Purpose", "X-Moz"} {
		v := strings.ToLower(r.Header.Get(h))
		if strings.Contains(v, "prefetch") || strings.Contains(v, "preview") || strings.Contains(v, "prerender") {
			return true
		}
	}
	return false
}

var botSubstrings = []string{
	"bot", "crawler", "spider", "slurp", "curl/", "wget/", "python-requests",
	"httpx", "go-http-client", "headless", "lighthouse", "pagespeed",
	"uptimerobot", "pingdom", "healthcheck", "kube-probe", "monitoring",
	"bingpreview", "facebookexternalhit", "whatsapp", "telegrambot", "discordbot",
	"semrush", "ahrefs", "mj12bot", "bytespider", "gptbot", "claudebot",
}

func IsBotUserAgent(ua string) bool {
	s := strings.ToLower(strings.TrimSpace(ua))
	if s == "" || len(s) < 8 {
		return true
	}
	for _, sub := range botSubstrings {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func ClassifyPathGroup(path string) string {
	p := strings.ToLower(strings.TrimSpace(path))
	switch {
	case p == "/" || p == "":
		return "landing"
	case p == "/about":
		return "about"
	case strings.HasPrefix(p, "/dashboard"):
		return "dashboard"
	case strings.HasPrefix(p, "/quickstart"):
		return "quickstart"
	case strings.HasPrefix(p, "/p/"):
		return "event_public"
	case strings.HasPrefix(p, "/party/"):
		return "event_manage"
	case strings.HasPrefix(p, "/buy_ticket/") || strings.HasPrefix(p, "/show_ticket_"):
		return "checkout"
	case strings.HasPrefix(p, "/scanner"):
		return "scanner"
	case strings.HasPrefix(p, "/auth/"):
		return "auth"
	case strings.HasPrefix(p, "/my_invitations") || strings.HasPrefix(p, "/tickets/"):
		return "tickets"
	default:
		return "other"
	}
}

func DailyVisitorHash(day, ip, ua string, salt []byte) string {
	h := sha256.New()
	h.Write(salt)
	h.Write([]byte("|"))
	h.Write([]byte(day))
	h.Write([]byte("|"))
	h.Write([]byte(ip))
	h.Write([]byte("|"))
	h.Write([]byte(ua))
	return hex.EncodeToString(h.Sum(nil))[:32]
}

func clientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(remoteAddr)
}
