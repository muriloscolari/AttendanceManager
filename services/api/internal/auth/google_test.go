package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestGoogleOAuthClient(t *testing.T) {
	verifier, challenge, err := GeneratePKCEPair()
	if err != nil {
		t.Fatalf("GeneratePKCEPair: %v", err)
	}
	if verifier == "" || challenge == "" || verifier == challenge {
		t.Fatalf("invalid PKCE pair: verifier=%q challenge=%q", verifier, challenge)
	}

	client := NewGoogleOAuthClient("cid", "csecret", "https://app.example.com/auth/google/callback")
	if !client.Enabled() {
		t.Fatal("expected client to be enabled")
	}

	authURL, err := client.BuildAuthorizationURL("state-123", challenge)
	if err != nil {
		t.Fatalf("BuildAuthorizationURL: %v", err)
	}
	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("parse authURL: %v", err)
	}
	q := parsed.Query()
	if q.Get("client_id") != "cid" || q.Get("state") != "state-123" || q.Get("code_challenge") != challenge || q.Get("code_challenge_method") != "S256" {
		t.Fatalf("unexpected authURL query: %v", q)
	}
	if !strings.Contains(q.Get("scope"), "email") {
		t.Fatalf("expected email scope, got %q", q.Get("scope"))
	}

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if err := r.ParseForm(); err != nil {
				t.Fatalf("parse form: %v", err)
			}
			if r.Form.Get("code") != "auth-code" || r.Form.Get("code_verifier") != verifier {
				t.Fatalf("unexpected token params: %v", r.Form)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"google-access-tok"}`))
		case "/userinfo":
			if r.Header.Get("Authorization") != "Bearer google-access-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sub":"gsub-1","email":"Ana@Example.com","email_verified":true,"given_name":"Ana","family_name":"Silva"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mock.Close()

	client.SetEndpointsForTest(mock.URL+"/auth", mock.URL+"/token", mock.URL+"/userinfo")
	tok, err := client.ExchangeCode(context.Background(), "auth-code", verifier)
	if err != nil || tok != "google-access-tok" {
		t.Fatalf("ExchangeCode got tok=%q err=%v", tok, err)
	}

	info, err := client.FetchUserInfo(context.Background(), tok)
	if err != nil {
		t.Fatalf("FetchUserInfo: %v", err)
	}
	if info.Sub != "gsub-1" || !info.EmailVerified || info.GivenName != "Ana" || info.FamilyName != "Silva" {
		t.Fatalf("unexpected userinfo: %+v", info)
	}
}
