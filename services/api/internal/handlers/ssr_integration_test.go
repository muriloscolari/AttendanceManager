package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/muriloscolari/attendancemanager/api/internal/auth"
	"github.com/muriloscolari/attendancemanager/api/internal/security"
)

func noRedirectClient(t *testing.T, srv *Server, tsURL string, userID int64, csrf string) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookie jar: %v", err)
	}
	base, _ := url.Parse(tsURL)
	pair, err := auth.GenerateTokenPair(srv.Cfg.SecretKey, userID, "owner")
	if err != nil {
		t.Fatalf("token pair: %v", err)
	}
	// Access tokens are bound to their refresh session, so the fixture must
	// persist the session just like a real login would.
	if err := srv.Repo.CreateRefreshSession(context.Background(), userID, pair.RefreshJTI, time.Now().Add(auth.RefreshTokenTTL)); err != nil {
		t.Fatalf("persist refresh session: %v", err)
	}
	jar.SetCookies(base, []*http.Cookie{ //nolint:gosec // test fixture
		{Name: auth.AccessCookieName, Value: pair.AccessToken, Path: "/"},   //nolint:gosec // test fixture
		{Name: auth.RefreshCookieName, Value: pair.RefreshToken, Path: "/"}, //nolint:gosec // test fixture
		{Name: security.CSRFCookieName, Value: csrf, Path: "/"},             //nolint:gosec // test fixture
	})
	return &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func formPost(t *testing.T, client *http.Client, target string, values url.Values) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatalf("new form request: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-CSRFToken", values.Get("csrf_token"))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("form post: %v", err)
	}
	return resp
}

func TestSSRPartyFlow(t *testing.T) {
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/render/pdf":
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write([]byte("%PDF-1.4 fake"))
		default:
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("fake-png"))
		}
	}))
	defer media.Close()

	srv := newTestServer(t, media.URL)
	owner, err := srv.Repo.CreateUser(context.Background(), "ssrowner", "Test", "ssrowner@example.com", "hash")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	csrf := security.GenerateCSRFToken(srv.Cfg.SecretKey)
	client := noRedirectClient(t, srv, ts.URL, owner.ID, csrf)

	// Land on the dashboard/quickstart and create a party.
	for _, path := range []string{"/about", "/quickstart", "/dashboard?manual=1", "/my_invitations", "/complete_profile"} {
		resp, err := client.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d", path, resp.StatusCode)
		}
	}
	// Logged-in users are redirected from the landing page to the dashboard.
	resp, err := client.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("GET / = %d", resp.StatusCode)
	}

	resp = formPost(t, client, ts.URL+"/party/create", url.Values{"party_name": {"Festa SSR"}, "csrf_token": {csrf}})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("create party = %d", resp.StatusCode)
	}
	location := resp.Header.Get("Location")
	_ = resp.Body.Close()
	if !strings.HasPrefix(location, "/party/") {
		t.Fatalf("unexpected redirect: %s", location)
	}
	partyID := strings.TrimPrefix(location, "/party/")

	resp, err = client.Get(ts.URL + "/party/" + partyID)
	if err != nil {
		t.Fatalf("party manager: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("party manager = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Guest CRUD and check-in through the JSON API.
	guestReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/party/api/"+partyID+"/guests", strings.NewReader(`{"name":"Convidado Teste"}`))
	guestReq.Header.Set("Content-Type", "application/json")
	guestReq.Header.Set("X-CSRFToken", csrf)
	resp, err = client.Do(guestReq)
	if err != nil {
		t.Fatalf("create guest: %v", err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create guest = %d", resp.StatusCode)
	}
	var guest struct {
		QRHash string `json:"qr_hash"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&guest)
	_ = resp.Body.Close()
	if guest.QRHash == "" {
		t.Fatal("guest qr_hash missing")
	}

	for _, tc := range []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodGet, "/party/api/" + partyID + "/guests", http.StatusOK},
		{http.MethodGet, "/party/api/" + partyID + "/stats", http.StatusOK},
		{http.MethodGet, "/party/api/" + partyID + "/checkin_data", http.StatusOK},
		{http.MethodGet, "/party/api/" + partyID + "/export/csv", http.StatusOK},
		{http.MethodGet, "/party/api/" + partyID + "/export/pdf", http.StatusOK},
		{http.MethodGet, "/party/api/" + partyID + "/preview_invite", http.StatusOK},
		{http.MethodGet, "/party/qr/" + guest.QRHash + ".png", http.StatusOK},
	} {
		req, _ := http.NewRequest(tc.method, ts.URL+tc.path, nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("%s %s = %d (%s)", tc.method, tc.path, resp.StatusCode, body)
		}
	}

	enterURL := ts.URL + "/party/api/" + partyID + "/guests/" + guest.QRHash + "/enter"
	for i, wantNew := range []bool{true, false} {
		req, _ := http.NewRequest(http.MethodPost, enterURL, nil)
		req.Header.Set("X-CSRFToken", csrf)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("enter %d: %v", i, err)
		}
		var payload struct {
			IsNewEntry bool `json:"is_new_entry"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&payload)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || payload.IsNewEntry != wantNew {
			t.Fatalf("enter %d = %d new=%v", i, resp.StatusCode, payload.IsNewEntry)
		}
	}

	// Font selection rejects values outside the allowlist.
	fontReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/party/api/"+partyID+"/font_selection",
		strings.NewReader(`{"font_name":"../../evil"}`))
	fontReq.Header.Set("Content-Type", "application/json")
	fontReq.Header.Set("X-CSRFToken", csrf)
	resp, err = client.Do(fontReq)
	if err != nil {
		t.Fatalf("font selection: %v", err)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid font = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Public page and scanner.
	party, err := srv.Repo.GetPartyByID(context.Background(), 1)
	if err != nil {
		t.Fatalf("get party: %v", err)
	}
	resp, err = client.Get(ts.URL + "/p/" + party.ShareableLinkID)
	if err != nil {
		t.Fatalf("public page: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("public page = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Unauthenticated GET /scanner?party_code=... must NOT authenticate or set party_code cookie.
	anonJar, _ := cookiejar.New(nil)
	anonClient := &http.Client{Jar: anonJar}
	getScanResp, err := anonClient.Get(ts.URL + "/scanner?party_code=" + party.PartyCode)
	if err != nil {
		t.Fatalf("anon scanner get: %v", err)
	}
	scanBody, _ := io.ReadAll(getScanResp.Body)
	_ = getScanResp.Body.Close()
	if strings.Contains(string(scanBody), "Escanear QR Code") {
		t.Fatal("GET /scanner?party_code=... must not authenticate scanner")
	}

	// Authenticated owner can open /party/{partyID}/scanner directly.
	authScanResp, err := client.Get(ts.URL + "/party/" + partyID + "/scanner")
	if err != nil || authScanResp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated party scanner failed: %d err=%v", authScanResp.StatusCode, err)
	}
	_ = authScanResp.Body.Close()

	base, _ := url.Parse(ts.URL)
	client.Jar.SetCookies(base, []*http.Cookie{{Name: "party_code", Value: party.PartyCode, Path: "/"}}) //nolint:gosec // test fixture
	resp, err = client.Get(ts.URL + "/scanner")
	if err != nil {
		t.Fatalf("scanner: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("scanner = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Cleanup endpoint.
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/party/api/"+partyID+"/guests/"+guest.QRHash, nil)
	delReq.Header.Set("X-CSRFToken", csrf)
	resp, err = client.Do(delReq)
	if err != nil {
		t.Fatalf("delete guest: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete guest = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
}

func TestLogoUploadAndMapsLink(t *testing.T) {
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("fake-png"))
	}))
	defer media.Close()

	srv := newTestServer(t, media.URL)
	owner, err := srv.Repo.CreateUser(context.Background(), "logowner", "Test", "logowner@example.com", "hash")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	party, err := srv.Repo.CreateParty(context.Background(), "Festa Logo", owner.ID)
	if err != nil {
		t.Fatalf("create party: %v", err)
	}

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	csrf := security.GenerateCSRFToken(srv.Cfg.SecretKey)
	client := noRedirectClient(t, srv, ts.URL, owner.ID, csrf)

	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for x := 0; x < 32; x++ {
		for y := 0; y < 32; y++ {
			img.Set(x, y, color.RGBA{R: 200, G: 30, B: 40, A: 255})
		}
	}
	var imageBuf bytes.Buffer
	if err := png.Encode(&imageBuf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("party_logo", "logo.png")
	if err != nil {
		t.Fatalf("multipart: %v", err)
	}
	if _, err := part.Write(imageBuf.Bytes()); err != nil {
		t.Fatalf("write part: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/party/"+strconv.FormatInt(party.ID, 10)+"/upload_logo", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-CSRFToken", csrf)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("upload logo: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload logo status = %d", resp.StatusCode)
	}
	var payload struct {
		Success bool   `json:"success"`
		LogoURL string `json:"logo_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode upload response: %v", err)
	}
	if !payload.Success || !strings.HasPrefix(payload.LogoURL, "/persistent/party_logos/") {
		t.Fatalf("unexpected logo response: %+v", payload)
	}
	logoResp, err := client.Get(ts.URL + payload.LogoURL)
	if err != nil {
		t.Fatalf("get logo: %v", err)
	}
	_ = logoResp.Body.Close()
	if logoResp.StatusCode != http.StatusOK {
		t.Fatalf("uploaded logo not served: %d", logoResp.StatusCode)
	}

	location := "Av. Paulista, 1000 - São Paulo, SP"
	if err := srv.Repo.UpdatePartyDetails(context.Background(), party.ID, party.Name, nil, &location, 0, false, nil, nil, nil); err != nil {
		t.Fatalf("update party location: %v", err)
	}
	resp, err = client.Get(ts.URL + "/p/" + party.ShareableLinkID)
	if err != nil {
		t.Fatalf("public page: %v", err)
	}
	page, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(page), "google.com/maps/search") {
		t.Fatal("public page is missing the Google Maps link")
	}
}

func TestServeQRCodeCachesRenderedInvite(t *testing.T) {
	var mediaCalls int
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mediaCalls++
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nCACHED"))
	}))
	defer media.Close()

	srv := newTestServer(t, media.URL)
	owner, _ := srv.Repo.CreateUser(context.Background(), "QROwner", "Test", "qrowner@example.com", "hash")
	party, _ := srv.Repo.CreateParty(context.Background(), "QRParty", owner.ID)
	guest, _ := srv.Repo.CreateFreeGuest(context.Background(), party.ID, owner.ID, "Alice", nil, "not_applicable", 0)

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	for i := 0; i < 3; i++ {
		resp, err := http.Get(ts.URL + "/party/qr/" + guest.QRHash + ".png")
		if err != nil {
			t.Fatalf("get qr %d: %v", i, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("get qr %d status = %d", i, resp.StatusCode)
		}
	}
	if mediaCalls != 1 {
		t.Fatalf("expected 1 media render call due to cache, got %d", mediaCalls)
	}
}
