package mediaclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealth(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ok.Close()

	if err := New(ok.URL, "").Health(context.Background()); err != nil {
		t.Fatalf("healthy media rejected: %v", err)
	}

	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer broken.Close()

	if err := New(broken.URL, "").Health(context.Background()); err == nil {
		t.Fatal("expected unhealthy media to fail")
	}

	down := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	down.Close()
	if err := New(down.URL, "").Health(context.Background()); err == nil {
		t.Fatal("expected closed server to fail")
	}
}

func TestRenderInviteSendsTokenAndPayload(t *testing.T) {
	var gotToken string
	var gotBody renderInviteRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/render/invite" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		gotToken = r.Header.Get("X-Internal-Token")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("png"))
	}))
	defer srv.Close()

	out, err := New(srv.URL, "secret-token").RenderInvite(context.Background(), "QR", "Ana", "Festa", "Montserrat-Regular", []byte("logo"))
	if err != nil {
		t.Fatalf("render invite: %v", err)
	}
	if string(out) != "png" {
		t.Fatalf("unexpected body: %q", out)
	}
	if gotToken != "secret-token" {
		t.Fatalf("missing internal token, got %q", gotToken)
	}
	if gotBody.QRData != "QR" || gotBody.GuestName != "Ana" || gotBody.PartyName != "Festa" {
		t.Fatalf("unexpected payload: %+v", gotBody)
	}
	if gotBody.LogoBase64 == nil || *gotBody.LogoBase64 != "bG9nbw==" {
		t.Fatalf("logo not base64 encoded: %v", gotBody.LogoBase64)
	}
}

func TestRenderInvitePropagatesErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	if _, err := New(srv.URL, "").RenderInvite(context.Background(), "QR", "Ana", "Festa", "Montserrat-Regular", nil); err == nil {
		t.Fatal("expected non-200 response to fail")
	}
}
