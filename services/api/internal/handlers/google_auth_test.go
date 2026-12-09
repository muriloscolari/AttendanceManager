package handlers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/muriloscolari/attendancemanager/api/internal/auth"
	"github.com/muriloscolari/attendancemanager/api/internal/security"
)

func TestTurnstileEnforcementAndRendering(t *testing.T) {
	turnstileMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		if r.Form.Get("response") == "valid-cf-token" {
			_, _ = w.Write([]byte(`{"success":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":false,"error-codes":["invalid-input-response"]}`))
	}))
	defer turnstileMock.Close()

	srv := newTestServer(t, "http://127.0.0.1:0")
	srv.Cfg.TurnstileSiteKey = "1x00000000000000000000AA"
	srv.Cfg.TurnstileSecretKey = "1x0000000000000000000000000000000AA"
	srv.Turnstile = security.NewTurnstileVerifier(srv.Cfg.TurnstileSiteKey, srv.Cfg.TurnstileSecretKey)
	srv.Turnstile.SetVerifyURLForTest(turnstileMock.URL)
	// Recreate renderer so it sees updated Turnstile config.
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	hash, err := auth.HashPassword("StrongPass123!")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	if _, err := srv.Repo.CreateUser(context.Background(), "Turnstile", "Tester", "turnstile@example.com", hash); err != nil {
		t.Fatalf("create user: %v", err)
	}

	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	csrf := security.GenerateCSRFToken(srv.Cfg.SecretKey)
	baseURL, _ := url.Parse(ts.URL)
	jar.SetCookies(baseURL, []*http.Cookie{{Name: security.CSRFCookieName, Value: csrf, Path: "/"}}) //nolint:gosec // test fixture

	// Invalid Turnstile token blocks login even with valid credentials.
	resp := formPost(t, client, ts.URL+"/auth/login", url.Values{
		"csrf_token":            {csrf},
		"email":                 {"turnstile@example.com"},
		"password":              {"StrongPass123!"},
		"cf-turnstile-response": {"bad-token"},
	})
	bodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(bodyBytes), "verificação anti-bot") {
		t.Fatalf("expected anti-bot error on invalid Turnstile token, got status=%d body=%s", resp.StatusCode, string(bodyBytes))
	}

	// Valid Turnstile token allows login.
	resp = formPost(t, client, ts.URL+"/auth/login", url.Values{
		"csrf_token":            {csrf},
		"email":                 {"turnstile@example.com"},
		"password":              {"StrongPass123!"},
		"cf-turnstile-response": {"valid-cf-token"},
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/dashboard" {
		t.Fatalf("expected 302 -> /dashboard with valid Turnstile token, got %d (%s)", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Invalid Turnstile token blocks scanner access.
	resp = formPost(t, client, ts.URL+"/scanner", url.Values{
		"csrf_token":            {csrf},
		"party_code":            {"ABC123"},
		"cf-turnstile-response": {""},
	})
	scannerBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(scannerBody), "verificação anti-bot") {
		t.Fatalf("expected anti-bot error on scanner login, got status=%d", resp.StatusCode)
	}
}

func TestGoogleOAuthFlow(t *testing.T) {
	var currentInfo auth.GoogleUserInfo
	googleMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"mock-access-token"}`))
		case "/userinfo":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(currentInfo)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer googleMock.Close()

	srv := newTestServer(t, "http://127.0.0.1:0")
	srv.Cfg.GoogleClientID = "test-google-cid"
	srv.Cfg.GoogleClientSecret = "test-google-secret"
	srv.Cfg.GoogleRedirectURI = "http://localhost/auth/google/callback"
	srv.GoogleOAuth = auth.NewGoogleOAuthClient(srv.Cfg.GoogleClientID, srv.Cfg.GoogleClientSecret, srv.Cfg.GoogleRedirectURI)
	srv.GoogleOAuth.SetEndpointsForTest(googleMock.URL+"/auth", googleMock.URL+"/token", googleMock.URL+"/userinfo")

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	runGoogleFlow := func(next string, info auth.GoogleUserInfo) (*http.Response, *http.Client) {
		currentInfo = info
		jar, _ := cookiejar.New(nil)
		client := &http.Client{
			Jar:           jar,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
		startURL := ts.URL + "/auth/google/login"
		if next != "" {
			startURL += "?next=" + url.QueryEscape(next)
		}
		startResp, err := client.Get(startURL)
		if err != nil {
			t.Fatalf("GET /auth/google/login: %v", err)
		}
		_ = startResp.Body.Close()
		if startResp.StatusCode != http.StatusFound {
			t.Fatalf("expected 302 from /auth/google/login, got %d", startResp.StatusCode)
		}
		loc, err := url.Parse(startResp.Header.Get("Location"))
		if err != nil {
			t.Fatalf("parse Location: %v", err)
		}
		state := loc.Query().Get("state")

		cbResp, err := client.Get(ts.URL + "/auth/google/callback?code=mock-code&state=" + url.QueryEscape(state))
		if err != nil {
			t.Fatalf("GET /auth/google/callback: %v", err)
		}
		return cbResp, client
	}

	// 1. New Google user is created and redirected to next target.
	resp, _ := runGoogleFlow("/my_invitations", auth.GoogleUserInfo{
		Sub:           "google-sub-100",
		Email:         "novo.google@example.com",
		EmailVerified: true,
		GivenName:     "Maria",
		FamilyName:    "Oliveira",
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/my_invitations" {
		t.Fatalf("expected redirect to /my_invitations, got %d (%s)", resp.StatusCode, resp.Header.Get("Location"))
	}
	u, err := srv.Repo.GetUserByGoogleSub(context.Background(), "google-sub-100")
	if err != nil || u.Email != "novo.google@example.com" || u.FirstName != "Maria" || u.LastName != "Oliveira" {
		t.Fatalf("unexpected created google user: user=%+v err=%v", u, err)
	}
	if auth.VerifyPassword("any-password", u.PasswordHash) {
		t.Fatal("passwordless Google user should never verify password login")
	}

	// 2. Existing verified email/password user gets auto-linked and keeps password.
	hash, _ := auth.HashPassword("ExistingPass123!")
	existing, err := srv.Repo.CreateUser(context.Background(), "João", "Souza", "joao@example.com", hash)
	if err != nil {
		t.Fatalf("create existing user: %v", err)
	}
	if err := srv.Repo.MarkUserEmailVerified(context.Background(), existing.ID); err != nil {
		t.Fatalf("mark verified: %v", err)
	}
	resp2, _ := runGoogleFlow("", auth.GoogleUserInfo{
		Sub:           "google-sub-200",
		Email:         "joao@example.com",
		EmailVerified: true,
		GivenName:     "João",
		FamilyName:    "Souza",
	})
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusFound || resp2.Header.Get("Location") != "/dashboard" {
		t.Fatalf("expected redirect to /dashboard on linked login, got %d", resp2.StatusCode)
	}
	linked, err := srv.Repo.GetUserByID(context.Background(), existing.ID)
	if err != nil || linked.GoogleSub == nil || *linked.GoogleSub != "google-sub-200" {
		t.Fatalf("expected google_sub linked to existing user, got %+v err=%v", linked, err)
	}
	if !auth.VerifyPassword("ExistingPass123!", linked.PasswordHash) {
		t.Fatal("verified user should keep password after Google link")
	}

	// 2b. Unverified pre-registered user (e.g. /api/v1/auth/register) has password cleared on Google link.
	preHash, _ := auth.HashPassword("AttackerPass123!")
	preUser, err := srv.Repo.CreateUser(context.Background(), "Pre", "Hijack", "prehijack@example.com", preHash)
	if err != nil {
		t.Fatalf("create unverified user: %v", err)
	}
	respPre, preClient := runGoogleFlow("", auth.GoogleUserInfo{
		Sub:           "google-sub-pre",
		Email:         "prehijack@example.com",
		EmailVerified: true,
		GivenName:     "Real",
		FamilyName:    "Owner",
	})
	_ = respPre.Body.Close()
	if respPre.StatusCode != http.StatusFound || respPre.Header.Get("Location") != "/dashboard" {
		t.Fatalf("expected redirect to /dashboard, got %d", respPre.StatusCode)
	}
	// Revoking the pre-hijack sessions bumps token_version; the tokens minted for
	// this login must use the new version or the user is logged out immediately.
	dashResp, err := preClient.Get(ts.URL + "/dashboard")
	if err != nil {
		t.Fatalf("GET /dashboard after Google link: %v", err)
	}
	_ = dashResp.Body.Close()
	isQuickStartRedirect := dashResp.StatusCode == http.StatusFound && dashResp.Header.Get("Location") == "/quickstart"
	if dashResp.StatusCode != http.StatusOK && !isQuickStartRedirect {
		t.Fatalf("Google login after revoking pre-hijack sessions must remain authenticated, got %d (Location=%s)", dashResp.StatusCode, dashResp.Header.Get("Location"))
	}
	afterPre, err := srv.Repo.GetUserByID(context.Background(), preUser.ID)
	if err != nil || afterPre.PasswordHash != "" {
		t.Fatalf("unverified pre-registered account must clear password_hash on Google link, got %q err=%v", afterPre.PasswordHash, err)
	}

	// 3. Unverified Google email is rejected.
	resp3, _ := runGoogleFlow("", auth.GoogleUserInfo{
		Sub:           "google-sub-unverified",
		Email:         "unverified@example.com",
		EmailVerified: false,
		GivenName:     "Fake",
	})
	_ = resp3.Body.Close()
	if resp3.StatusCode != http.StatusFound || resp3.Header.Get("Location") != "/auth/login" {
		t.Fatalf("expected redirect to /auth/login for unverified email, got %d (%s)", resp3.StatusCode, resp3.Header.Get("Location"))
	}
	if _, err := srv.Repo.GetUserByEmail(context.Background(), "unverified@example.com"); err == nil {
		t.Fatal("unverified Google email should not create a user")
	}
}
