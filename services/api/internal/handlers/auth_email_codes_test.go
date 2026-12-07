package handlers

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/muriloscolari/attendancemanager/api/internal/auth"
	"github.com/muriloscolari/attendancemanager/api/internal/repository"
	"github.com/muriloscolari/attendancemanager/api/internal/security"
	"net/http/httptest"
)

func extractSixDigitCode(t *testing.T, text string) string {
	t.Helper()
	re := regexp.MustCompile(`\b\d{6}\b`)
	m := re.FindString(text)
	if m == "" {
		t.Fatalf("expected 6-digit code in email text: %q", text)
	}
	return m
}

func TestSignupEmailVerificationAndPasswordReset(t *testing.T) {
	srv := newTestServer(t, "http://127.0.0.1:1")
	spy := &spyMailer{}
	srv.Mailer = spy
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	ctx := context.Background()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	csrf := security.GenerateCSRFToken(srv.Cfg.SecretKey)
	u, _ := url.Parse(ts.URL)
	jar.SetCookies(u, []*http.Cookie{{Name: security.CSRFCookieName, Value: csrf, Path: "/"}}) //nolint:gosec // test cookie fixture

	// 1. Mismatched confirm_password must be rejected and not send email.
	badResp := formPost(t, client, ts.URL+"/auth/signup", url.Values{
		"first_name":       {"Novo"},
		"last_name":        {"Usuario"},
		"email":            {"novo.auth@example.com"},
		"password":         {"SenhaForte123"},
		"confirm_password": {"Diferente123"},
		"csrf_token":       {csrf},
	})
	_ = badResp.Body.Close()
	if spy.count() != 0 {
		t.Fatalf("expected 0 emails on mismatched password, got %d", spy.count())
	}

	// 2. Valid signup sends 6-digit code and does NOT create user yet.
	okResp := formPost(t, client, ts.URL+"/auth/signup", url.Values{
		"first_name":       {"Novo"},
		"last_name":        {"Usuario"},
		"email":            {"novo.auth@example.com"},
		"password":         {"SenhaForte123"},
		"confirm_password": {"SenhaForte123"},
		"csrf_token":       {csrf},
	})
	_ = okResp.Body.Close()
	if okResp.StatusCode != http.StatusFound || okResp.Header.Get("Location") != "/auth/verify_email" {
		t.Fatalf("expected redirect to /auth/verify_email, got %d %s", okResp.StatusCode, okResp.Header.Get("Location"))
	}
	if _, err := srv.Repo.GetUserByEmail(ctx, "novo.auth@example.com"); err != repository.ErrNotFound {
		t.Fatalf("user should not exist before code verification, err=%v", err)
	}
	if spy.count() != 1 {
		t.Fatalf("expected 1 verification email, got %d", spy.count())
	}

	// Resend generates a new code.
	resendResp := formPost(t, client, ts.URL+"/auth/verify_email/resend", url.Values{"csrf_token": {csrf}})
	_ = resendResp.Body.Close()
	if spy.count() != 2 {
		t.Fatalf("expected 2 emails after resend, got %d", spy.count())
	}
	code := extractSixDigitCode(t, spy.list()[1].Text)

	// Wrong code does not create user.
	wrongVerify := formPost(t, client, ts.URL+"/auth/verify_email", url.Values{
		"code":       {"000000"},
		"csrf_token": {csrf},
	})
	_ = wrongVerify.Body.Close()
	if _, err := srv.Repo.GetUserByEmail(ctx, "novo.auth@example.com"); err != repository.ErrNotFound {
		t.Fatalf("user should not exist after wrong code")
	}

	// Correct code creates user and logs in.
	goodVerify := formPost(t, client, ts.URL+"/auth/verify_email", url.Values{
		"code":       {code},
		"csrf_token": {csrf},
	})
	_ = goodVerify.Body.Close()
	if goodVerify.StatusCode != http.StatusFound || goodVerify.Header.Get("Location") != "/dashboard" {
		t.Fatalf("expected redirect to /dashboard after verification, got %d %s", goodVerify.StatusCode, goodVerify.Header.Get("Location"))
	}
	createdUser, err := srv.Repo.GetUserByEmail(ctx, "novo.auth@example.com")
	if err != nil {
		t.Fatalf("expected verified user to exist: %v", err)
	}

	// 3. Forgot password sends 6-digit reset code.
	forgotResp := formPost(t, client, ts.URL+"/auth/forgot_password", url.Values{
		"email":      {"novo.auth@example.com"},
		"csrf_token": {csrf},
	})
	_ = forgotResp.Body.Close()
	if forgotResp.StatusCode != http.StatusFound || forgotResp.Header.Get("Location") != "/auth/reset_password" {
		t.Fatalf("expected redirect to /auth/reset_password, got %d", forgotResp.StatusCode)
	}
	if spy.count() != 3 {
		t.Fatalf("expected 3 emails after forgot_password, got %d", spy.count())
	}
	resetCode := extractSixDigitCode(t, spy.list()[2].Text)

	resetResp := formPost(t, client, ts.URL+"/auth/reset_password", url.Values{
		"email":            {"novo.auth@example.com"},
		"code":             {resetCode},
		"password":         {"NovaSenha456"},
		"confirm_password": {"NovaSenha456"},
		"csrf_token":       {csrf},
	})
	_ = resetResp.Body.Close()
	if resetResp.StatusCode != http.StatusFound || resetResp.Header.Get("Location") != "/auth/login" {
		t.Fatalf("expected redirect to /auth/login, got %d %s", resetResp.StatusCode, resetResp.Header.Get("Location"))
	}

	updatedUser, _ := srv.Repo.GetUserByID(ctx, createdUser.ID)
	if auth.VerifyPassword("SenhaForte123", updatedUser.PasswordHash) {
		t.Fatal("old password should no longer verify")
	}
	if !auth.VerifyPassword("NovaSenha456", updatedUser.PasswordHash) {
		t.Fatal("new password should verify")
	}
	_ = strings.TrimSpace("")
}
