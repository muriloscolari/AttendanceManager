package security

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTurnstileVerifier(t *testing.T) {
	disabled := NewTurnstileVerifier("", "")
	if disabled.Enabled() {
		t.Fatal("expected disabled verifier when keys are empty")
	}
	ok, err := disabled.Verify(context.Background(), "", "127.0.0.1")
	if err != nil || !ok {
		t.Fatalf("disabled verifier should allow requests, got ok=%v err=%v", ok, err)
	}

	t.Run("empty token fails closed", func(t *testing.T) {
		v := NewTurnstileVerifier("site", "secret")
		ok, err := v.Verify(context.Background(), "   ", "1.2.3.4")
		if err != nil || ok {
			t.Fatalf("expected false, nil for empty token; got ok=%v err=%v", ok, err)
		}
	})

	t.Run("validates siteverify success", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseForm(); err != nil {
				t.Fatalf("parse form: %v", err)
			}
			if r.Form.Get("secret") != "secret" || r.Form.Get("response") != "good-tok" || r.Form.Get("remoteip") != "1.2.3.4" {
				t.Fatalf("unexpected form payload: %v", r.Form)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true}`))
		}))
		defer srv.Close()

		v := NewTurnstileVerifier("site", "secret")
		v.SetVerifyURLForTest(srv.URL)
		ok, err := v.Verify(context.Background(), "good-tok", "1.2.3.4")
		if err != nil || !ok {
			t.Fatalf("expected ok=true, err=nil; got ok=%v err=%v", ok, err)
		}
	})

	t.Run("rejects failed verification and server errors", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("err") == "1" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":false,"error-codes":["invalid-input-response"]}`))
		}))
		defer srv.Close()

		v := NewTurnstileVerifier("site", "secret")
		v.SetVerifyURLForTest(srv.URL)
		ok, err := v.Verify(context.Background(), "bad-tok", "1.2.3.4")
		if err != nil || ok {
			t.Fatalf("expected ok=false, err=nil; got ok=%v err=%v", ok, err)
		}

		v.SetVerifyURLForTest(srv.URL + "?err=1")
		ok, err = v.Verify(context.Background(), "any-tok", "1.2.3.4")
		if err != nil || ok {
			t.Fatalf("expected fail-closed ok=false on 500; got ok=%v err=%v", ok, err)
		}
	})
}
