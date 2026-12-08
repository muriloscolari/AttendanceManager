package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/muriloscolari/attendancemanager/api/internal/payment"
	"github.com/muriloscolari/attendancemanager/api/internal/security"
)

func csrfOnlyClient(t *testing.T, tsURL, csrf string) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookie jar: %v", err)
	}
	base, _ := url.Parse(tsURL)
	jar.SetCookies(base, []*http.Cookie{ //nolint:gosec // test fixture
		{Name: security.CSRFCookieName, Value: csrf, Path: "/"}, //nolint:gosec // test fixture
	})
	return &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func TestSignupUsesFirstAndLastNameAndEmailAvailability(t *testing.T) {
	srv := newTestServer(t, "http://127.0.0.1:1")
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	csrf := security.GenerateCSRFToken(srv.Cfg.SecretKey)
	client := csrfOnlyClient(t, ts.URL, csrf)

	resp := formPost(t, client, ts.URL+"/auth/signup", url.Values{
		"first_name": {"Ana"},
		"last_name":  {"Silva"},
		"email":      {"ana@example.com"},
		"password":   {"senha-segura"},
		"csrf_token": {csrf},
	})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("signup status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	user, err := srv.Repo.GetUserByEmail(context.Background(), "ana@example.com")
	if err != nil {
		t.Fatalf("get user: %v", err)
	}
	if user.FirstName != "Ana" || user.LastName != "Silva" || user.DisplayName() != "Ana Silva" {
		t.Fatalf("unexpected user name: %+v", user)
	}

	resp, body := doJSON(t, client, ts.URL+"/auth/email_availability", http.MethodPost,
		`{"email":"ana@example.com"}`, map[string]string{"X-CSRFToken": csrf})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("availability status = %d body=%s", resp.StatusCode, body)
	}
	var unavailable struct {
		Valid     bool `json:"valid"`
		Available bool `json:"available"`
	}
	if err := json.Unmarshal(body, &unavailable); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !unavailable.Valid || unavailable.Available {
		t.Fatalf("existing email must be valid and unavailable: %+v", unavailable)
	}

	_, body = doJSON(t, client, ts.URL+"/auth/email_availability", http.MethodPost,
		`{"email":"nova@example.com"}`, map[string]string{"X-CSRFToken": csrf})
	var available struct {
		Valid     bool `json:"valid"`
		Available bool `json:"available"`
	}
	_ = json.Unmarshal(body, &available)
	if !available.Valid || !available.Available {
		t.Fatalf("new email must be available: %+v", available)
	}
}

func TestSalesPauseOnlyOwnerAndBlocksPublicPurchase(t *testing.T) {
	srv := newTestServer(t, "http://127.0.0.1:1")
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	ctx := context.Background()

	owner, err := srv.Repo.CreateUser(ctx, "Dono", "Teste", "dono@example.com", "hash")
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	party, err := srv.Repo.CreateParty(ctx, "Pausa", owner.ID)
	if err != nil {
		t.Fatalf("create party: %v", err)
	}
	if err := srv.Repo.UpdatePartyDetails(ctx, party.ID, party.Name, nil, nil, 0, true, nil, nil, nil); err != nil {
		t.Fatalf("allow public purchase: %v", err)
	}
	if err := srv.Repo.UpdateUserProfile(ctx, owner.ID, "12345678900", "11999999999"); err != nil {
		t.Fatalf("profile: %v", err)
	}

	csrf := security.GenerateCSRFToken(srv.Cfg.SecretKey)
	client := noRedirectClient(t, srv, ts.URL, owner.ID, csrf)

	resp, body := doJSON(t, client, ts.URL+"/party/"+strconv.FormatInt(party.ID, 10)+"/sales_pause", http.MethodPost,
		`{"action":"pause","duration_hours":24}`, map[string]string{"X-CSRFToken": csrf})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pause status = %d body=%s", resp.StatusCode, body)
	}
	paused, err := srv.Repo.GetPartyByID(ctx, party.ID)
	if err != nil || !paused.SalesPaused || paused.SalesPausedUntil == nil {
		t.Fatalf("party not paused: %+v err=%v", paused, err)
	}

	// Public purchase must be blocked while paused.
	formResp := formPost(t, client, ts.URL+"/buy_ticket/party/"+strconv.FormatInt(party.ID, 10), url.Values{
		"quantity":     {"1"},
		"guest_name_1": {"Ana"},
		"csrf_token":   {csrf},
	})
	if formResp.StatusCode != http.StatusFound {
		t.Fatalf("paused purchase status = %d", formResp.StatusCode)
	}
	if loc := formResp.Header.Get("Location"); !strings.HasPrefix(loc, "/p/") {
		t.Fatalf("paused purchase should redirect to public page, got %s", loc)
	}
	_ = formResp.Body.Close()

	resp, body = doJSON(t, client, ts.URL+"/party/"+strconv.FormatInt(party.ID, 10)+"/sales_pause", http.MethodPost,
		`{"action":"resume"}`, map[string]string{"X-CSRFToken": csrf})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resume status = %d body=%s", resp.StatusCode, body)
	}
	resumed, _ := srv.Repo.GetPartyByID(ctx, party.ID)
	if resumed.SalesPaused {
		t.Fatal("party should be resumed")
	}
}

func TestCollaboratorCannotChangePriceOrPublicSales(t *testing.T) {
	srv := newTestServer(t, "http://127.0.0.1:1")
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	ctx := context.Background()

	owner, err := srv.Repo.CreateUser(ctx, "Dono", "Preco", "preco-owner@example.com", "hash")
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	collab, err := srv.Repo.CreateUser(ctx, "Colab", "Preco", "preco-collab@example.com", "hash")
	if err != nil {
		t.Fatalf("create collaborator: %v", err)
	}
	party, err := srv.Repo.CreateParty(ctx, "Preco", owner.ID)
	if err != nil {
		t.Fatalf("create party: %v", err)
	}
	if err := srv.Repo.UpdatePartyDetails(ctx, party.ID, party.Name, nil, nil, 5000, false, nil, nil, nil); err != nil {
		t.Fatalf("set price: %v", err)
	}
	if _, err := srv.Repo.AddCollaborator(ctx, party.ID, collab.ID); err != nil {
		t.Fatalf("add collaborator: %v", err)
	}

	target := ts.URL + "/party/" + strconv.FormatInt(party.ID, 10) + "/update_details"
	csrf := security.GenerateCSRFToken(srv.Cfg.SecretKey)
	collabClient := noRedirectClient(t, srv, ts.URL, collab.ID, csrf)

	// A collaborator cannot zero the ticket price or enable public sales.
	resp, body := doJSON(t, collabClient, target, http.MethodPost,
		`{"party_name":"Preco","ticket_price":"0.00","allow_public_purchase":true}`,
		map[string]string{"X-CSRFToken": csrf})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("collaborator price update status = %d body=%s", resp.StatusCode, body)
	}
	resp, body = doJSON(t, collabClient, target, http.MethodPost,
		`{"party_name":"Preco","allow_public_purchase":true}`,
		map[string]string{"X-CSRFToken": csrf})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("collaborator public sales update status = %d body=%s", resp.StatusCode, body)
	}
	unchanged, err := srv.Repo.GetPartyByID(ctx, party.ID)
	if err != nil {
		t.Fatalf("reload party: %v", err)
	}
	if unchanged.TicketPriceCents != 5000 || unchanged.AllowPublicPurchase {
		t.Fatalf("collaborator changed financial settings: price=%d public=%v", unchanged.TicketPriceCents, unchanged.AllowPublicPurchase)
	}

	// Non-financial edits still succeed and preserve the existing price.
	resp, body = doJSON(t, collabClient, target, http.MethodPost,
		`{"party_name":"Preco Renomeado"}`,
		map[string]string{"X-CSRFToken": csrf})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("collaborator details update status = %d body=%s", resp.StatusCode, body)
	}
	renamed, _ := srv.Repo.GetPartyByID(ctx, party.ID)
	if renamed.Name != "Preco Renomeado" || renamed.TicketPriceCents != 5000 {
		t.Fatalf("unexpected party after collaborator edit: name=%q price=%d", renamed.Name, renamed.TicketPriceCents)
	}

	// The owner can change the price, including to zero.
	ownerClient := noRedirectClient(t, srv, ts.URL, owner.ID, csrf)
	resp, body = doJSON(t, ownerClient, target, http.MethodPost,
		`{"party_name":"Preco Renomeado","ticket_price":"0.00"}`,
		map[string]string{"X-CSRFToken": csrf})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner price update status = %d body=%s", resp.StatusCode, body)
	}
	updated, _ := srv.Repo.GetPartyByID(ctx, party.ID)
	if updated.TicketPriceCents != 0 {
		t.Fatalf("owner should be able to zero the price, got %d", updated.TicketPriceCents)
	}
}

func TestGuestLimitReturnsConflict(t *testing.T) {
	srv := newTestServer(t, "http://127.0.0.1:1")
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	ctx := context.Background()

	owner, err := srv.Repo.CreateUser(ctx, "Dono", "Limite", "limite@example.com", "hash")
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	party, err := srv.Repo.CreateParty(ctx, "Limite", owner.ID)
	if err != nil {
		t.Fatalf("create party: %v", err)
	}
	max := 1
	if err := srv.Repo.UpdatePartyDetails(ctx, party.ID, party.Name, nil, nil, 0, true, nil, nil, &max); err != nil {
		t.Fatalf("set limit: %v", err)
	}

	csrf := security.GenerateCSRFToken(srv.Cfg.SecretKey)
	client := noRedirectClient(t, srv, ts.URL, owner.ID, csrf)
	target := ts.URL + "/party/api/" + strconv.FormatInt(party.ID, 10) + "/guests"

	resp, body := doJSON(t, client, target, http.MethodPost, `{"name":"Primeiro"}`, map[string]string{"X-CSRFToken": csrf})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("first guest status = %d body=%s", resp.StatusCode, body)
	}
	resp, body = doJSON(t, client, target, http.MethodPost, `{"name":"Segundo"}`, map[string]string{"X-CSRFToken": csrf})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("second guest status = %d body=%s", resp.StatusCode, body)
	}
}

func TestFreeMultiTicketPurchaseCreatesOrder(t *testing.T) {
	srv := newTestServer(t, "http://127.0.0.1:1")
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	ctx := context.Background()

	buyer, err := srv.Repo.CreateUser(ctx, "Comprador", "Teste", "comprador@example.com", "hash")
	if err != nil {
		t.Fatalf("create buyer: %v", err)
	}
	if err := srv.Repo.UpdateUserProfile(ctx, buyer.ID, "12345678900", "11999999999"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	party, err := srv.Repo.CreateParty(ctx, "Grátis", buyer.ID)
	if err != nil {
		t.Fatalf("create party: %v", err)
	}
	maxGuests := 2
	if err := srv.Repo.UpdatePartyDetails(ctx, party.ID, party.Name, nil, nil, 0, true, nil, nil, &maxGuests); err != nil {
		t.Fatalf("enable public purchase: %v", err)
	}

	// The public page must expose the free-ticket CTA when public purchase is on.
	publicResp, err := ts.Client().Get(ts.URL + "/p/" + party.ShareableLinkID)
	if err != nil {
		t.Fatalf("get public page: %v", err)
	}
	publicBody := new(strings.Builder)
	_, _ = io.Copy(publicBody, publicResp.Body)
	_ = publicResp.Body.Close()
	if !strings.Contains(publicBody.String(), "Obter Ingresso Gratuito") {
		t.Fatal("public page should show the free ticket CTA")
	}

	csrf := security.GenerateCSRFToken(srv.Cfg.SecretKey)
	client := noRedirectClient(t, srv, ts.URL, buyer.ID, csrf)
	resp := formPost(t, client, ts.URL+"/buy_ticket/party/"+strconv.FormatInt(party.ID, 10), url.Values{
		"quantity":     {"2"},
		"guest_name_1": {"Ana"},
		"guest_name_2": {"Bia"},
		"csrf_token":   {csrf},
	})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("free purchase status = %d", resp.StatusCode)
	}
	location := resp.Header.Get("Location")
	_ = resp.Body.Close()
	if !strings.HasPrefix(location, "/show_ticket_order/") {
		t.Fatalf("unexpected free purchase redirect: %s", location)
	}
	resp, err = client.Get(ts.URL + location)
	if err != nil {
		t.Fatalf("order page: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("order page status = %d", resp.StatusCode)
	}
	bodyBytes := new(strings.Builder)
	_, _ = io.Copy(bodyBytes, resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(bodyBytes.String(), "Ana") || !strings.Contains(bodyBytes.String(), "Bia") {
		t.Fatalf("order page should list both guests")
	}

	guests, err := srv.Repo.ListAllGuestsForExport(ctx, party.ID)
	if err != nil {
		t.Fatalf("list guests: %v", err)
	}
	if len(guests) != 2 {
		t.Fatalf("expected 2 guests, got %d", len(guests))
	}
	paidCount := 0
	for _, g := range guests {
		if g.PaymentStatus == "not_applicable" {
			paidCount++
		}
	}
	if paidCount != 2 {
		t.Fatalf("expected 2 confirmed free tickets, got %d", paidCount)
	}

	// The next purchase must return to the purchase page with feedback.
	resp = formPost(t, client, ts.URL+"/buy_ticket/party/"+strconv.FormatInt(party.ID, 10), url.Values{
		"quantity":     {"1"},
		"guest_name_1": {"Terceiro"},
		"csrf_token":   {csrf},
	})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("over-capacity purchase status = %d", resp.StatusCode)
	}
	if location := resp.Header.Get("Location"); !strings.HasPrefix(location, "/buy_ticket/party/") {
		t.Fatalf("over-capacity purchase should return to buy page, got %s", location)
	}
	_ = resp.Body.Close()
}

func TestPaidMultiTicketOrderAndWebhook(t *testing.T) {
	var checkedChargeID string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/transparents/create":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"id":"chg_multi","brCode":"000201PIX","brCodeBase64":"iVBORw0KGgo=","status":"PENDING"}}`))
		case "/transparents/check":
			checkedChargeID = r.URL.Query().Get("id")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"id":"chg_multi","status":"PAID","amount":2000}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()

	srv := newTestServer(t, "http://127.0.0.1:1")
	srv.Cfg.PaymentProvider = "abacatepay"
	srv.Cfg.AbacateWebhookSecret = "whsec-test"
	srv.Abacate = payment.NewAbacateClient("test-key")
	srv.Abacate.SetBaseURL(provider.URL)
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	ctx := context.Background()

	buyer, err := srv.Repo.CreateUser(ctx, "Comprador", "Pago", "pago@example.com", "hash")
	if err != nil {
		t.Fatalf("create buyer: %v", err)
	}
	if err := srv.Repo.UpdateUserProfile(ctx, buyer.ID, "12345678900", "11999999999"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	party, err := srv.Repo.CreateParty(ctx, "Pago", buyer.ID)
	if err != nil {
		t.Fatalf("create party: %v", err)
	}
	max := 10
	if err := srv.Repo.UpdatePartyDetails(ctx, party.ID, party.Name, nil, nil, 1000, true, nil, nil, &max); err != nil {
		t.Fatalf("set details: %v", err)
	}

	// The public page must expose the paid-ticket CTA when public purchase is on.
	publicResp, err := ts.Client().Get(ts.URL + "/p/" + party.ShareableLinkID)
	if err != nil {
		t.Fatalf("get public page: %v", err)
	}
	publicBody := new(strings.Builder)
	_, _ = io.Copy(publicBody, publicResp.Body)
	_ = publicResp.Body.Close()
	if !strings.Contains(publicBody.String(), "Comprar Ingresso") {
		t.Fatal("public page should show the paid ticket CTA")
	}

	csrf := security.GenerateCSRFToken(srv.Cfg.SecretKey)
	client := noRedirectClient(t, srv, ts.URL, buyer.ID, csrf)
	resp := formPost(t, client, ts.URL+"/buy_ticket/party/"+strconv.FormatInt(party.ID, 10), url.Values{
		"quantity":     {"2"},
		"guest_name_1": {"Ana"},
		"guest_name_2": {"Bia"},
		"csrf_token":   {csrf},
	})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("purchase status = %d", resp.StatusCode)
	}
	location := resp.Header.Get("Location")
	_ = resp.Body.Close()
	if !strings.HasPrefix(location, "/show_ticket_order/") {
		t.Fatalf("unexpected redirect: %s", location)
	}
	token := strings.TrimPrefix(location, "/show_ticket_order/")
	order, err := srv.Repo.GetTicketOrderByPublicToken(ctx, token)
	if err != nil {
		t.Fatalf("get order: %v", err)
	}
	if order.Quantity != 2 || order.TotalPriceCents != 2000 || order.PaymentStatus != "pending" {
		t.Fatalf("unexpected order: %+v", order)
	}
	if order.PaymentChargeID == nil || *order.PaymentChargeID != "chg_multi" {
		t.Fatalf("charge not persisted: %+v", order)
	}

	webhookBody := `{"event":"transparent.completed","data":{"transparent":{"id":"chg_multi","amount":2000}}}`
	resp, body := doJSON(t, ts.Client(), ts.URL+"/webhooks/abacatepay?webhookSecret=whsec-test", http.MethodPost, webhookBody, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("webhook status = %d body=%s", resp.StatusCode, body)
	}
	if checkedChargeID != "chg_multi" {
		t.Fatalf("provider was not consulted, charge id = %q", checkedChargeID)
	}
	paid, err := srv.Repo.GetTicketOrderByPublicToken(ctx, token)
	if err != nil || paid.PaymentStatus != "paid" {
		t.Fatalf("order not paid: %+v err=%v", paid, err)
	}
	guests, err := srv.Repo.ListGuestsByOrderID(ctx, paid.ID)
	if err != nil || len(guests) != 2 {
		t.Fatalf("guests: len=%d err=%v", len(guests), err)
	}
	for _, g := range guests {
		if g.PaymentStatus != "paid" || g.PurchasePriceCents == nil || *g.PurchasePriceCents != 1000 {
			t.Fatalf("guest not paid correctly: %+v", g)
		}
	}

	// The buyer can rename a paid ticket.
	resp = formPost(t, client, ts.URL+"/show_ticket_order/"+token+"/guests/"+guests[0].QRHash+"/name", url.Values{
		"name":       {"Ana Renomeada"},
		"csrf_token": {csrf},
	})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("rename status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	renamed, err := srv.Repo.ListGuestsByOrderID(ctx, paid.ID)
	if err != nil {
		t.Fatalf("list renamed guests: %v", err)
	}
	found := false
	for _, g := range renamed {
		if g.Name == "Ana Renomeada" {
			found = true
		}
	}
	if !found {
		t.Fatalf("guest name was not updated: %+v", renamed)
	}
}

func TestFaviconIsServed(t *testing.T) {
	srv := newTestServer(t, "http://127.0.0.1:1")
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	resp, err := ts.Client().Get(ts.URL + "/favicon.ico")
	if err != nil {
		t.Fatalf("get favicon: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("favicon status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "image/png") {
		t.Fatalf("favicon content-type = %q", ct)
	}
}

func TestDashboardShowsGuestCountAndOwnerName(t *testing.T) {
	srv := newTestServer(t, "http://127.0.0.1:1")
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	ctx := context.Background()

	owner, err := srv.Repo.CreateUser(ctx, "Dono", "Dashboard", "dash@example.com", "hash")
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	collab, err := srv.Repo.CreateUser(ctx, "Colab", "Dashboard", "dash-collab@example.com", "hash")
	if err != nil {
		t.Fatalf("create collaborator: %v", err)
	}
	party, err := srv.Repo.CreateParty(ctx, "Dashboard Party", owner.ID)
	if err != nil {
		t.Fatalf("create party: %v", err)
	}
	if _, err := srv.Repo.AddCollaborator(ctx, party.ID, collab.ID); err != nil {
		t.Fatalf("add collaborator: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := srv.Repo.CreateFreeGuest(ctx, party.ID, owner.ID, fmt.Sprintf("Guest %d", i), nil, "not_applicable", 0); err != nil {
			t.Fatalf("create guest: %v", err)
		}
	}

	csrf := security.GenerateCSRFToken(srv.Cfg.SecretKey)
	ownerClient := noRedirectClient(t, srv, ts.URL, owner.ID, csrf)
	resp, err := ownerClient.Get(ts.URL + "/dashboard")
	if err != nil {
		t.Fatalf("owner dashboard: %v", err)
	}
	body := new(strings.Builder)
	_, _ = io.Copy(body, resp.Body)
	_ = resp.Body.Close()
	if !regexp.MustCompile(`Convidados</dt>\s*<dd[^>]*>2</dd>`).MatchString(body.String()) {
		t.Fatalf("owner dashboard should show 2 guests")
	}

	collabClient := noRedirectClient(t, srv, ts.URL, collab.ID, csrf)
	resp, err = collabClient.Get(ts.URL + "/dashboard")
	if err != nil {
		t.Fatalf("collaborator dashboard: %v", err)
	}
	body.Reset()
	_, _ = io.Copy(body, resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(body.String(), "Organizador: Dono Dashboard") {
		t.Fatalf("collaborator dashboard should show the owner name")
	}
	if !regexp.MustCompile(`Convidados</dt>\s*<dd[^>]*>2</dd>`).MatchString(body.String()) {
		t.Fatalf("collaborator dashboard should show 2 guests")
	}
}
