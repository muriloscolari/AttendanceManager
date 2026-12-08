package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	apiembed "github.com/muriloscolari/attendancemanager/api"
	"github.com/muriloscolari/attendancemanager/api/internal/auth"
	"github.com/muriloscolari/attendancemanager/api/internal/config"
	"github.com/muriloscolari/attendancemanager/api/internal/database"
	"github.com/muriloscolari/attendancemanager/api/internal/mediaclient"
	"github.com/muriloscolari/attendancemanager/api/internal/repository"
	"github.com/muriloscolari/attendancemanager/api/internal/security"
	"github.com/muriloscolari/attendancemanager/api/internal/storage"
	"github.com/muriloscolari/attendancemanager/api/internal/web"
)

func newTestServer(t *testing.T, mediaURL string) *Server {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping PostgreSQL integration test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)

	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	if err := database.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	cfg := config.Config{
		SecretKey:            strings.Repeat("k", 32),
		SessionCookieSecure:  false,
		TrustProxyCount:      0,
		MaxBodyBytes:         10 * 1024 * 1024,
		StorageBasePath:      t.TempDir(),
		PartyLogosFolder:     "party_logos",
		PaymentQRCodesFolder: "payment_qrcodes",
	}
	stor, err := storage.New(ctx, cfg)
	if err != nil {
		t.Fatalf("storage: %v", err)
	}
	renderer, err := web.NewRendererFromFS(apiembed.WebFS, cfg, time.UTC)
	if err != nil {
		t.Fatalf("renderer: %v", err)
	}
	staticFS, err := fs.Sub(apiembed.WebFS, "web/static")
	if err != nil {
		t.Fatalf("static fs: %v", err)
	}

	return &Server{
		Cfg:      cfg,
		Repo:     repository.New(pool),
		Storage:  stor,
		Media:    mediaclient.New(mediaURL, "test-token"),
		Renderer: renderer,
		StaticFS: staticFS,
		BRLoc:    time.UTC,
	}
}

func doJSON(t *testing.T, client *http.Client, url, method, body string, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	var reader *bytes.Reader
	if body == "" {
		reader = bytes.NewReader(nil)
	} else {
		reader = bytes.NewReader([]byte(body))
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(resp.Body)
	return resp, buf.Bytes()
}

func TestAPIAuthFlowAndReadyz(t *testing.T) {
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer media.Close()

	srv := newTestServer(t, media.URL)
	router := srv.Router()
	ts := httptest.NewServer(router)
	defer ts.Close()
	client := ts.Client()

	suffix := time.Now().UnixNano()
	registerBody := `{"username":"user` + strconv.FormatInt(suffix, 10) + `","email":"u` + strconv.FormatInt(suffix, 10) + `@example.com","password":"StrongPassword123!"}`
	resp, data := doJSON(t, client, ts.URL+"/api/v1/auth/register", http.MethodPost, registerBody, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register status %d: %s", resp.StatusCode, data)
	}
	var pair struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(data, &pair); err != nil {
		t.Fatalf("decode pair: %v", err)
	}

	resp, data = doJSON(t, client, ts.URL+"/api/v1/me", http.MethodGet, "", map[string]string{
		"Authorization": "Bearer " + pair.AccessToken,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("me status %d: %s", resp.StatusCode, data)
	}

	// Rotate once and ensure the old token cannot be reused.
	resp, data = doJSON(t, client, ts.URL+"/api/v1/auth/refresh", http.MethodPost,
		`{"refresh_token":"`+pair.RefreshToken+`"}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("refresh status %d: %s", resp.StatusCode, data)
	}
	resp, _ = doJSON(t, client, ts.URL+"/api/v1/auth/refresh", http.MethodPost,
		`{"refresh_token":"`+pair.RefreshToken+`"}`, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("reused refresh token should be rejected, got %d", resp.StatusCode)
	}

	// Readiness depends on the database and on the media service.
	resp, data = doJSON(t, client, ts.URL+"/readyz", http.MethodGet, "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("readyz should be ok: %d %s", resp.StatusCode, data)
	}
	media.Close()
	resp, _ = doJSON(t, client, ts.URL+"/readyz", http.MethodGet, "", nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("readyz should fail without media, got %d", resp.StatusCode)
	}
}

func TestAPILoginRateLimit(t *testing.T) {
	srv := newTestServer(t, "http://127.0.0.1:1")
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	client := ts.Client()

	sawLimit := false
	for i := 0; i < 20; i++ {
		resp, _ := doJSON(t, client, ts.URL+"/api/v1/auth/login", http.MethodPost,
			`{"email":"nobody@example.com","password":"wrong"}`, nil)
		if resp.StatusCode == http.StatusTooManyRequests {
			sawLimit = true
			if resp.Header.Get("Retry-After") == "" {
				t.Fatal("429 response must include Retry-After")
			}
			break
		}
	}
	if !sawLimit {
		t.Fatal("expected login attempts to be rate limited")
	}
}

func TestAPIRegisterRequiresEmailVerification(t *testing.T) {
	srv := newTestServer(t, "http://127.0.0.1:1")
	spy := &spyMailer{}
	srv.Mailer = spy
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	ctx := context.Background()
	client := ts.Client()

	const email = "api-verify@example.com"
	registerBody := `{"first_name":"Api","last_name":"Verify","email":"` + email + `","password":"StrongPassword123!"}`
	resp, data := doJSON(t, client, ts.URL+"/api/v1/auth/register", http.MethodPost, registerBody, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("register status = %d body=%s", resp.StatusCode, data)
	}
	if _, err := srv.Repo.GetUserByEmail(ctx, email); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("account must not exist before e-mail verification, err=%v", err)
	}

	msgs := spy.list()
	if len(msgs) != 1 {
		t.Fatalf("expected 1 verification email, got %d", len(msgs))
	}
	code := extractSixDigitCode(t, msgs[0].Text)

	wrong := "000000"
	if wrong == code {
		wrong = "111111"
	}
	resp, data = doJSON(t, client, ts.URL+"/api/v1/auth/verify_email", http.MethodPost,
		`{"email":"`+email+`","code":"`+wrong+`"}`, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("wrong code status = %d body=%s", resp.StatusCode, data)
	}

	resp, data = doJSON(t, client, ts.URL+"/api/v1/auth/verify_email", http.MethodPost,
		`{"email":"`+email+`","code":"`+code+`"}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("verify status = %d body=%s", resp.StatusCode, data)
	}
	var pair struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(data, &pair); err != nil || pair.AccessToken == "" {
		t.Fatalf("expected token pair after verification, got %s (err=%v)", data, err)
	}
	user, err := srv.Repo.GetUserByEmail(ctx, email)
	if err != nil {
		t.Fatalf("get user: %v", err)
	}
	if user.EmailVerifiedAt == nil {
		t.Fatal("verified account must have email_verified_at set")
	}

	// The code is single-use.
	resp, _ = doJSON(t, client, ts.URL+"/api/v1/auth/verify_email", http.MethodPost,
		`{"email":"`+email+`","code":"`+code+`"}`, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("reused code status = %d, want 400", resp.StatusCode)
	}

	// Password login now works for the verified account.
	resp, data = doJSON(t, client, ts.URL+"/api/v1/auth/login", http.MethodPost,
		`{"email":"`+email+`","password":"StrongPassword123!"}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d body=%s", resp.StatusCode, data)
	}
}

func TestLogoutInvalidatesAccessToken(t *testing.T) {
	srv := newTestServer(t, "http://127.0.0.1:1")
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	ctx := context.Background()

	user, err := srv.Repo.CreateUser(ctx, "Logout", "Token", "logout-token@example.com", "hash")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	pair, err := auth.GenerateTokenPair(srv.Cfg.SecretKey, user.ID, user.DisplayName(), user.TokenVersion)
	if err != nil {
		t.Fatalf("token pair: %v", err)
	}
	if err := srv.Repo.CreateRefreshSession(ctx, user.ID, pair.RefreshJTI, time.Now().Add(auth.RefreshTokenTTL)); err != nil {
		t.Fatalf("persist session: %v", err)
	}

	meWithToken := func() int {
		resp, _ := doJSON(t, ts.Client(), ts.URL+"/api/v1/me", http.MethodGet, "", map[string]string{
			"Authorization": "Bearer " + pair.AccessToken,
		})
		return resp.StatusCode
	}
	if got := meWithToken(); got != http.StatusOK {
		t.Fatalf("/api/v1/me before logout = %d, want 200", got)
	}

	csrf := security.GenerateCSRFToken(srv.Cfg.SecretKey)
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/auth/logout", nil)
	if err != nil {
		t.Fatalf("logout request: %v", err)
	}
	req.AddCookie(&http.Cookie{Name: auth.AccessCookieName, Value: pair.AccessToken, Path: "/"})   //nolint:gosec // test fixture
	req.AddCookie(&http.Cookie{Name: auth.RefreshCookieName, Value: pair.RefreshToken, Path: "/"}) //nolint:gosec // test fixture
	req.AddCookie(&http.Cookie{Name: security.CSRFCookieName, Value: csrf, Path: "/"})             //nolint:gosec // test fixture
	req.Header.Set("X-CSRFToken", csrf)
	logoutClient := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := logoutClient.Do(req)
	if err != nil {
		t.Fatalf("logout: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("logout status = %d, want 302", resp.StatusCode)
	}

	// The cookie is cleared, but a previously stolen access token must also fail.
	if got := meWithToken(); got != http.StatusUnauthorized {
		t.Fatalf("/api/v1/me after logout = %d, want 401", got)
	}
}
