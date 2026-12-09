package handlers

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/muriloscolari/attendancemanager/api/internal/security"
	"github.com/muriloscolari/attendancemanager/api/internal/telemetry"
)

const (
	adminSessionCookieName = "entriq_admin_session"
	adminCSRFCookieName    = "entriq_admin_csrf"
)

var (
	adminRevokedMu sync.RWMutex
	adminRevoked   = make(map[string]int64)
)

func revokeAdminNonce(nonce string, expUnix int64) {
	if nonce == "" {
		return
	}
	now := time.Now().Unix()
	adminRevokedMu.Lock()
	defer adminRevokedMu.Unlock()
	for k, exp := range adminRevoked {
		if exp < now {
			delete(adminRevoked, k)
		}
	}
	adminRevoked[nonce] = expUnix
}

func isAdminNonceRevoked(nonce string) bool {
	if nonce == "" {
		return true
	}
	adminRevokedMu.RLock()
	exp, found := adminRevoked[nonce]
	adminRevokedMu.RUnlock()
	return found && exp >= time.Now().Unix()
}

func parseAllowedCIDRs(raw string) []*net.IPNet {
	var nets []*net.IPNet
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		_, ipNet, err := net.ParseCIDR(p)
		if err == nil && ipNet != nil {
			nets = append(nets, ipNet)
		}
	}
	return nets
}

func (s *Server) adminIPMiddleware(allowedNets []*net.IPNet) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Never allow access through reverse proxies / Cloudflare Tunnel.
			for _, hdr := range []string{
				"X-Forwarded-For", "Forwarded", "CF-Connecting-IP", "X-Real-IP",
				"True-Client-IP", "X-Client-IP", "X-Forwarded-Host", "X-Forwarded-Proto",
			} {
				if strings.TrimSpace(r.Header.Get(hdr)) != "" {
					http.Error(w, "Forbidden: proxy headers are not allowed on admin port", http.StatusForbidden)
					return
				}
			}
			host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
			if err != nil {
				host = strings.TrimSpace(r.RemoteAddr)
			}
			ip := net.ParseIP(host)
			if ip == nil {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			allowed := false
			for _, ipNet := range allowedNets {
				if ipNet.Contains(ip) {
					allowed = true
					break
				}
			}
			if !allowed {
				http.Error(w, "Forbidden: Tailscale/local network only", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func adminHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, private")
		w.Header().Set("Pragma", "no-cache")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) adminSigningKey() []byte {
	h := sha256.Sum256([]byte("entriq-admin-session-v1:" + s.Cfg.SecretKey))
	return h[:]
}

func (s *Server) adminCSRFSecret() string {
	h := sha256.Sum256([]byte("entriq-admin-csrf-v1:" + s.Cfg.SecretKey))
	return hex.EncodeToString(h[:])
}

func (s *Server) ensureAdminCSRFCookie(w http.ResponseWriter, r *http.Request) string {
	secret := s.adminCSRFSecret()
	if c, err := r.Cookie(adminCSRFCookieName); err == nil && security.ValidateCSRFToken(secret, c.Value) {
		return c.Value
	}
	token := security.GenerateCSRFToken(secret)
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Tailscale transport may be plain HTTP
		Name:     adminCSRFCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil,
	})
	return token
}

func (s *Server) adminCSRFMiddleware(next http.Handler) http.Handler {
	secret := s.adminCSRFSecret()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		cookie, err := r.Cookie(adminCSRFCookieName)
		if err != nil || !security.ValidateCSRFToken(secret, cookie.Value) {
			http.Error(w, "Bad Request: admin CSRF token missing or invalid", http.StatusBadRequest)
			return
		}
		provided := r.Header.Get(security.CSRFHeaderName)
		if provided == "" {
			provided = r.FormValue(security.CSRFFormField)
		}
		if provided == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(cookie.Value)) != 1 {
			http.Error(w, "Bad Request: admin CSRF token mismatch", http.StatusBadRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) signAdminSession(username string) string {
	exp := time.Now().Add(8 * time.Hour).Unix()
	nonceBytes := make([]byte, 12)
	_, _ = rand.Read(nonceBytes)
	payload := fmt.Sprintf("%s|%d|%s", base64.RawURLEncoding.EncodeToString([]byte(username)), exp, hex.EncodeToString(nonceBytes))
	mac := hmac.New(sha256.New, s.adminSigningKey())
	mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payload + "." + sig
}

func (s *Server) parseAdminSession(cookieVal string) (username string, exp int64, nonce string, ok bool) {
	parts := strings.Split(cookieVal, ".")
	if len(parts) != 2 {
		return "", 0, "", false
	}
	payload, sigB64 := parts[0], parts[1]
	mac := hmac.New(sha256.New, s.adminSigningKey())
	mac.Write([]byte(payload))
	expectedSig := mac.Sum(nil)
	gotSig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil || !hmac.Equal(expectedSig, gotSig) {
		return "", 0, "", false
	}
	fields := strings.Split(payload, "|")
	if len(fields) != 3 {
		return "", 0, "", false
	}
	expVal, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || time.Now().Unix() > expVal {
		return "", 0, "", false
	}
	nonceVal := fields[2]
	if isAdminNonceRevoked(nonceVal) {
		return "", 0, "", false
	}
	userBytes, err := base64.RawURLEncoding.DecodeString(fields[0])
	if err != nil {
		return "", 0, "", false
	}
	user := string(userBytes)
	if !constantTimeEqualStr(user, s.Cfg.AdminUsername) {
		return "", 0, "", false
	}
	return user, expVal, nonceVal, true
}

func (s *Server) verifyAdminSession(cookieVal string) (string, bool) {
	user, _, _, ok := s.parseAdminSession(cookieVal)
	return user, ok
}

func constantTimeEqualStr(a, b string) bool {
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

func (s *Server) requireAdminAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.Cfg.IsAdminEnabled() {
			http.Error(w, "Admin disabled", http.StatusServiceUnavailable)
			return
		}
		c, err := r.Cookie(adminSessionCookieName)
		if err != nil {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		if _, ok := s.verifyAdminSession(c.Value); !ok {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) AdminRouter() http.Handler {
	r := chi.NewRouter()
	allowedNets := parseAllowedCIDRs(s.Cfg.AdminAllowedCIDRs)
	loginLimiter := security.NewRateLimiter(5, 5)
	apiLimiter := security.NewRateLimiter(60, 30)

	r.Use(s.adminIPMiddleware(allowedNets))
	r.Use(middleware.Recoverer)
	r.Use(security.SecurityHeadersMiddleware)
	r.Use(adminHeadersMiddleware)
	r.Use(security.MaxBodyMiddleware(1 << 20))
	r.Use(s.adminCSRFMiddleware)

	r.Handle("/static/*", http.StripPrefix("/static/", http.FileServer(http.FS(s.StaticFS))))
	r.With(loginLimiter.Middleware).HandleFunc("/login", s.handleAdminLogin)
	r.Post("/logout", s.handleAdminLogout)

	r.Group(func(pr chi.Router) {
		pr.Use(s.requireAdminAuth)
		pr.Get("/", s.handleAdminDashboard)
		pr.With(apiLimiter.MiddlewareAll).Get("/api/overview", s.handleAdminOverviewAPI)
		pr.With(apiLimiter.MiddlewareAll).Get("/api/users", s.handleAdminUsersAPI)
		pr.With(apiLimiter.MiddlewareAll).Get("/api/parties", s.handleAdminPartiesAPI)
		pr.With(apiLimiter.MiddlewareAll).Get("/api/orders", s.handleAdminOrdersAPI)
	})

	return r
}

func (s *Server) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	if !s.Cfg.IsAdminEnabled() {
		http.Error(w, "Admin disabled", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodGet {
		if c, err := r.Cookie(adminSessionCookieName); err == nil {
			if _, ok := s.verifyAdminSession(c.Value); ok {
				http.Redirect(w, r, "/", http.StatusFound)
				return
			}
		}
		s.Renderer.Render(w, r, "admin_login.html", map[string]any{
			"csrf_token":     s.ensureAdminCSRFCookie(w, r),
			"flash_messages": []any{},
		})
		return
	}

	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")
	userOK := constantTimeEqualStr(username, s.Cfg.AdminUsername)
	passOK := constantTimeEqualStr(password, s.Cfg.AdminPassword)
	if !userOK || !passOK {
		s.Renderer.Render(w, r, "admin_login.html", map[string]any{
			"error":          "Credenciais inválidas.",
			"csrf_token":     s.ensureAdminCSRFCookie(w, r),
			"flash_messages": []any{},
		})
		return
	}

	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Tailscale transport may be plain HTTP
		Name:     adminSessionCookieName,
		Value:    s.signAdminSession(s.Cfg.AdminUsername),
		Path:     "/",
		MaxAge:   8 * 3600,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil,
	})
	http.Redirect(w, r, "/", http.StatusFound)
}

func (s *Server) handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(adminSessionCookieName); err == nil {
		if _, exp, nonce, ok := s.parseAdminSession(c.Value); ok {
			revokeAdminNonce(nonce, exp)
		}
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Tailscale transport may be plain HTTP
		Name:     adminSessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil,
	})
	http.Redirect(w, r, "/login", http.StatusFound)
}

func (s *Server) handleAdminDashboard(w http.ResponseWriter, r *http.Request) {
	s.Renderer.Render(w, r, "admin_dashboard.html", map[string]any{
		"csrf_token":           s.ensureAdminCSRFCookie(w, r),
		"flash_messages":       []any{},
		"admin_username":       s.Cfg.AdminUsername,
		"platform_fee_percent": s.Cfg.MercadoPagoPlatformFeePercent,
		"pix_fee_percent":      s.Cfg.MercadoPagoPixFeePercent,
		"payment_provider":     s.Cfg.PaymentProvider,
		"public_base_url":      s.Cfg.PublicBaseURL,
	})
}

func (s *Server) handleAdminOverviewAPI(w http.ResponseWriter, r *http.Request) {
	days := 30
	if raw := strings.TrimSpace(r.URL.Query().Get("days")); raw != "" {
		if d, err := strconv.Atoi(raw); err == nil && (d == 7 || d == 30 || d == 90) {
			days = d
		}
	}
	ctx := r.Context()
	overview, err := s.Repo.GetAdminOverview(ctx, s.BRLoc)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao carregar overview"})
		return
	}
	series, err := s.Repo.GetAdminDailySeries(ctx, days, s.BRLoc)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao carregar série diária"})
		return
	}
	pathGroups, err := s.Repo.GetAdminPathGroups(ctx, days, s.BRLoc)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao carregar páginas"})
		return
	}
	topParties, err := s.Repo.GetAdminTopParties(ctx, 10)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao carregar top eventos"})
		return
	}

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	dbOK := s.Repo.Ping(ctx) == nil
	mediaOK := false
	if s.Media != nil {
		mCtx, mCancel := context.WithTimeout(ctx, 2*time.Second)
		mediaOK = s.Media.Health(mCtx) == nil
		mCancel()
	}

	poolStat := s.Repo.PoolStats()
	var telQueued int
	var telFlushed, telDropped int64
	if s.Telemetry != nil {
		telQueued, telFlushed, telDropped = s.Telemetry.Stats()
	}
	var recentLogs []telemetry.LogEntry
	if s.LogRing != nil {
		recentLogs = s.LogRing.Recent(40)
	}
	sysMetrics := telemetry.ReadSystemMetrics()

	writeJSON(w, http.StatusOK, map[string]any{
		"overview":    overview,
		"series":      series,
		"path_groups": pathGroups,
		"top_parties": topParties,
		"system": map[string]any{
			"goroutines":           runtime.NumGoroutine(),
			"heap_alloc_mb":        float64(mem.HeapAlloc) / (1024 * 1024),
			"sys_mb":               float64(mem.Sys) / (1024 * 1024),
			"cpu_percent":          sysMetrics.CPUPercent,
			"host_mem_used_mb":     sysMetrics.HostMemUsedMB,
			"host_mem_total_mb":    sysMetrics.HostMemTotalMB,
			"host_mem_percent":     sysMetrics.HostMemPercent,
			"container_mem_mb":     sysMetrics.ContainerMemMB,
			"container_mem_max_mb": sysMetrics.ContainerMemMaxMB,
			"db_ok":                dbOK,
			"media_ok":             mediaOK,
			"db_total_conns":       poolStat.TotalConns(),
			"db_acquired_conns":    poolStat.AcquiredConns(),
			"db_idle_conns":        poolStat.IdleConns(),
			"telemetry_queued":     telQueued,
			"telemetry_flushed":    telFlushed,
			"telemetry_dropped":    telDropped,
		},
		"logs": recentLogs,
	})
}

func (s *Server) handleAdminUsersAPI(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	rows, err := s.Repo.SearchAdminUsers(r.Context(), q, 50)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao buscar usuários"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": rows})
}

func (s *Server) handleAdminPartiesAPI(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	rows, err := s.Repo.SearchAdminParties(r.Context(), q, 50)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao buscar eventos"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"parties": rows})
}

func (s *Server) handleAdminOrdersAPI(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	status := r.URL.Query().Get("status")
	rows, err := s.Repo.SearchAdminOrders(r.Context(), q, status, 50)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao buscar pedidos"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"orders": rows})
}
