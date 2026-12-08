package handlers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/muriloscolari/attendancemanager/api/internal/mailer"
	"github.com/muriloscolari/attendancemanager/api/internal/mediaclient"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
	"github.com/muriloscolari/attendancemanager/api/internal/payment"
	"github.com/muriloscolari/attendancemanager/api/internal/security"
)

type spyMailer struct {
	mu       sync.Mutex
	messages []mailer.Message
}

func (m *spyMailer) Enabled() bool { return true }

func (m *spyMailer) Send(_ context.Context, msg mailer.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.messages = append(m.messages, msg)
	return nil
}

func (m *spyMailer) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.messages)
}

func (m *spyMailer) list() []mailer.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]mailer.Message, len(m.messages))
	copy(out, m.messages)
	return out
}

func TestGuestCheckoutMixedCartCouponEmailAndAntiHijack(t *testing.T) {
	// Mock AbacatePay + Mock Media service.
	providerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/transparents/create":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"id":           "charge_cart_1",
					"brCode":       "000201PIX",
					"brCodeBase64": "iVBORw0KGgo=",
					"status":       "PENDING",
				},
			})
		case "/transparents/check":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"id":     "charge_cart_1",
					"status": "PAID",
					"amount": 9500,
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer providerSrv.Close()

	mediaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/render/invite" {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nFAKE"))
			return
		}
		http.NotFound(w, r)
	}))
	defer mediaSrv.Close()

	srv := newTestServer(t, providerSrv.URL)
	srv.Cfg.PaymentProvider = "abacatepay"
	srv.Cfg.AbacateWebhookSecret = "whsec-test"
	srv.Abacate = payment.NewAbacateClient("test-key")
	srv.Abacate.SetBaseURL(providerSrv.URL)
	spy := &spyMailer{}
	srv.Mailer = spy
	srv.Media = mediaclient.New(mediaSrv.URL, "test-token")
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	srv.Cfg.PublicBaseURL = ts.URL

	ctx := context.Background()
	owner, _ := srv.Repo.CreateUser(ctx, "Org", "Silva", "org@example.com", "hash")
	party, _ := srv.Repo.CreateParty(ctx, "Balada Entriq", owner.ID)
	_ = srv.Repo.UpdatePartyDetails(ctx, party.ID, party.Name, nil, nil, 0, true, nil, nil, nil)

	csrfOwner := security.GenerateCSRFToken(srv.Cfg.SecretKey)
	ownerClient := noRedirectClient(t, srv, ts.URL, owner.ID, csrfOwner)

	// 1. Create two tiers via API: Pista (R$ 30) and VIP (R$ 70).
	resp, body := doJSON(t, ownerClient, ts.URL+"/party/api/"+strconv.FormatInt(party.ID, 10)+"/tiers", http.MethodPost,
		`{"name":"Pista","price_brl":"30,00","sort_order":1}`, map[string]string{"X-CSRFToken": csrfOwner})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create pista tier: %d %s", resp.StatusCode, body)
	}
	var pistaRes struct{ Tier models.TicketTier }
	_ = json.Unmarshal([]byte(body), &pistaRes)

	resp, body = doJSON(t, ownerClient, ts.URL+"/party/api/"+strconv.FormatInt(party.ID, 10)+"/tiers", http.MethodPost,
		`{"name":"VIP","price_brl":"70,00","sort_order":2}`, map[string]string{"X-CSRFToken": csrfOwner})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create vip tier: %d %s", resp.StatusCode, body)
	}
	var vipRes struct{ Tier models.TicketTier }
	_ = json.Unmarshal([]byte(body), &vipRes)

	// 2. Create promo coupon VIP50 restricted to VIP tier.
	resp, body = doJSON(t, ownerClient, ts.URL+"/party/api/"+strconv.FormatInt(party.ID, 10)+"/coupons", http.MethodPost,
		`{"code":"VIP50","promoter_name":"Carlos","discount_type":"percent","discount_value":50,"tier_ids":[`+strconv.FormatInt(vipRes.Tier.ID, 10)+`]}`,
		map[string]string{"X-CSRFToken": csrfOwner})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create coupon: %d %s", resp.StatusCode, body)
	}

	// 2b. Collaborator must receive 403 Forbidden on tier/coupon APIs (owner-only).
	collab, _ := srv.Repo.CreateUser(ctx, "Collab", "User", "collab@example.com", "hash")
	if _, err := srv.Repo.AddCollaborator(ctx, party.ID, collab.ID); err != nil {
		t.Fatalf("add collaborator: %v", err)
	}
	collabCSRF := security.GenerateCSRFToken(srv.Cfg.SecretKey)
	collabClient := noRedirectClient(t, srv, ts.URL, collab.ID, collabCSRF)
	cResp, _ := doJSON(t, collabClient, ts.URL+"/party/api/"+strconv.FormatInt(party.ID, 10)+"/coupons", http.MethodPost,
		`{"code":"FREE100","discount_type":"percent","discount_value":100}`, map[string]string{"X-CSRFToken": collabCSRF})
	if cResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for collaborator creating coupon, got %d", cResp.StatusCode)
	}
	tResp, _ := doJSON(t, collabClient, ts.URL+"/party/api/"+strconv.FormatInt(party.ID, 10)+"/tiers", http.MethodPost,
		`{"name":"FreeTier","price_brl":"0,00"}`, map[string]string{"X-CSRFToken": collabCSRF})
	if tResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for collaborator creating tier, got %d", tResp.StatusCode)
	}

	// 3. Anonymous guest client validates coupon via AJAX.
	jar, _ := cookiejar.New(nil)
	guestClient := &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	guestCSRF := security.GenerateCSRFToken(srv.Cfg.SecretKey)
	u, _ := url.Parse(ts.URL)
	jar.SetCookies(u, []*http.Cookie{{Name: security.CSRFCookieName, Value: guestCSRF, Path: "/"}}) //nolint:gosec // test cookie fixture

	// GET buy page without login must succeed (200, not redirect to /auth/login!).
	getBuy, err := guestClient.Get(ts.URL + "/buy_ticket/party/" + strconv.FormatInt(party.ID, 10) + "?cupom=VIP50")
	if err != nil {
		t.Fatalf("get buy page: %v", err)
	}
	_ = getBuy.Body.Close()
	if getBuy.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on guest buy page, got %d", getBuy.StatusCode)
	}
	for _, ck := range jar.Cookies(u) {
		if ck.Name == security.CSRFCookieName && ck.Value != "" {
			guestCSRF = ck.Value
		}
	}

	valPayload := `{"code":"VIP50","items":[{"tier_id":` + strconv.FormatInt(pistaRes.Tier.ID, 10) + `,"quantity":2},{"tier_id":` + strconv.FormatInt(vipRes.Tier.ID, 10) + `,"quantity":1}]}`
	resp, body = doJSON(t, guestClient, ts.URL+"/buy_ticket/party/"+strconv.FormatInt(party.ID, 10)+"/validate_coupon", http.MethodPost,
		valPayload, map[string]string{security.CSRFHeaderName: guestCSRF})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"total_cents":9500`) {
		t.Fatalf("validate coupon failed: %d %s", resp.StatusCode, body)
	}

	// 4. Guest submits mixed-cart checkout (2x Pista + 1x VIP + VIP50 = R$ 95,00).
	formResp := formPost(t, guestClient, ts.URL+"/buy_ticket/party/"+strconv.FormatInt(party.ID, 10), url.Values{
		"tier_qty_" + strconv.FormatInt(pistaRes.Tier.ID, 10):               {"2"},
		"tier_" + strconv.FormatInt(pistaRes.Tier.ID, 10) + "_guest_name_1": {"Ana Visitante"},
		"tier_" + strconv.FormatInt(pistaRes.Tier.ID, 10) + "_guest_name_2": {"Bia Visitante"},
		"tier_qty_" + strconv.FormatInt(vipRes.Tier.ID, 10):                 {"1"},
		"tier_" + strconv.FormatInt(vipRes.Tier.ID, 10) + "_guest_name_1":   {"Leo VIP"},
		"coupon_code":     {"VIP50"},
		"buyer_name":      {"Ana Visitante"},
		"buyer_email":     {"visitante@example.com"},
		"buyer_tax_id":    {"52998224725"},
		"buyer_cellphone": {"11999999999"},
		"csrf_token":      {guestCSRF},
	})
	if formResp.StatusCode != http.StatusFound {
		t.Fatalf("guest checkout status = %d", formResp.StatusCode)
	}
	orderLoc := formResp.Header.Get("Location")
	_ = formResp.Body.Close()
	if !strings.HasPrefix(orderLoc, "/show_ticket_order/") {
		t.Fatalf("unexpected redirect: %s", orderLoc)
	}
	orderToken := strings.TrimPrefix(orderLoc, "/show_ticket_order/")

	// Another guest browser knowing only visitante@example.com must NOT receive the pending orderToken.
	otherJar, _ := cookiejar.New(nil)
	otherClient := &http.Client{
		Jar: otherJar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	otherGet, _ := otherClient.Get(ts.URL + "/buy_ticket/party/" + strconv.FormatInt(party.ID, 10))
	_ = otherGet.Body.Close()
	var otherCSRF string
	for _, ck := range otherJar.Cookies(u) {
		if ck.Name == security.CSRFCookieName && ck.Value != "" {
			otherCSRF = ck.Value
		}
	}
	hijackOrderResp := formPost(t, otherClient, ts.URL+"/buy_ticket/party/"+strconv.FormatInt(party.ID, 10), url.Values{
		"tier_qty_" + strconv.FormatInt(pistaRes.Tier.ID, 10):               {"1"},
		"tier_" + strconv.FormatInt(pistaRes.Tier.ID, 10) + "_guest_name_1": {"Attacker"},
		"buyer_name":      {"Attacker"},
		"buyer_email":     {"visitante@example.com"},
		"buyer_tax_id":    {"52998224725"},
		"buyer_cellphone": {"11999999999"},
		"csrf_token":      {otherCSRF},
	})
	_ = hijackOrderResp.Body.Close()
	if loc := hijackOrderResp.Header.Get("Location"); strings.Contains(loc, orderToken) {
		t.Fatalf("pending orderToken leaked to another unauthenticated client via email lookup: %s", loc)
	}

	// 5. Confirm payment via webhook; email should be sent exactly once with 3 PNG attachments.
	whResp, err := http.Post(ts.URL+"/webhooks/abacatepay?webhookSecret="+srv.Cfg.AbacateWebhookSecret, "application/json",
		strings.NewReader(`{"event":"transparent.completed","data":{"transparent":{"id":"charge_cart_1","amount":9500}}}`))
	if err != nil {
		t.Fatalf("webhook post: %v", err)
	}
	_ = whResp.Body.Close()
	if whResp.StatusCode != http.StatusOK {
		t.Fatalf("webhook status = %d", whResp.StatusCode)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && spy.count() == 0 {
		time.Sleep(25 * time.Millisecond)
	}
	if spy.count() != 1 {
		t.Fatalf("expected 1 confirmation email, got %d", spy.count())
	}
	msgs := spy.list()
	if msgs[0].To != "visitante@example.com" || len(msgs[0].Attachments) != 3 {
		t.Fatalf("unexpected email: to=%s attachments=%d", msgs[0].To, len(msgs[0].Attachments))
	}

	// Polling status again must NOT send a second email.
	pollResp, _ := guestClient.Get(ts.URL + "/payment/check_order_status/" + orderToken)
	_ = pollResp.Body.Close()
	time.Sleep(100 * time.Millisecond)
	if spy.count() != 1 {
		t.Fatalf("expected idempotent 1 email after polling, got %d", spy.count())
	}

	// 6. Guest buyer can rename a guest using their manage_token cookie; another client cannot.
	order, _ := srv.Repo.GetTicketOrderByPublicToken(ctx, orderToken)
	guests, _ := srv.Repo.ListGuestsByOrderID(ctx, order.ID)
	renameURL := ts.URL + "/show_ticket_order/" + orderToken + "/guests/" + guests[0].QRHash + "/name"
	renameResp := formPost(t, guestClient, renameURL, url.Values{"name": {"Ana Atualizada"}, "csrf_token": {guestCSRF}})
	_ = renameResp.Body.Close()
	if renameResp.StatusCode != http.StatusFound {
		t.Fatalf("guest rename status = %d", renameResp.StatusCode)
	}
	attackerClient := noRedirectClient(t, srv, ts.URL, owner.ID, csrfOwner)
	atkResp := formPost(t, attackerClient, renameURL, url.Values{"name": {"Hack"}, "csrf_token": {csrfOwner}})
	_ = atkResp.Body.Close()
	if atkResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner rename, got %d", atkResp.StatusCode)
	}

	// 7. Anti-hijack: creating a password account with visitante@example.com does NOT auto-claim,
	//    and tampered claim link fails; valid signed claim link from email succeeds.
	hijackUser, _ := srv.Repo.CreateUser(ctx, "Fake", "User", "visitante@example.com", "hash")
	if tickets, _ := srv.Repo.ListUserPurchasedTickets(ctx, hijackUser.ID); len(tickets) != 0 {
		t.Fatalf("expected 0 tickets before claim, got %d", len(tickets))
	}
	hijackClient := noRedirectClient(t, srv, ts.URL, hijackUser.ID, csrfOwner)
	badClaim, _ := hijackClient.Get(ts.URL + "/tickets/claim/" + orderToken + "?sig=tampered")
	_ = badClaim.Body.Close()
	if tickets, _ := srv.Repo.ListUserPurchasedTickets(ctx, hijackUser.ID); len(tickets) != 0 {
		t.Fatalf("expected 0 tickets after tampered claim, got %d", len(tickets))
	}

	// Extract real claim URL from sent email HTML.
	idx := strings.Index(msgs[0].HTML, "/tickets/claim/")
	if idx == -1 {
		t.Fatal("expected claim URL in guest confirmation email")
	}
	rest := msgs[0].HTML[idx:]
	endIdx := strings.Index(rest, `"`)
	claimPath := rest[:endIdx]
	goodClaim, _ := hijackClient.Get(ts.URL + claimPath)
	_ = goodClaim.Body.Close()
	if tickets, _ := srv.Repo.ListUserPurchasedTickets(ctx, hijackUser.ID); len(tickets) != 3 {
		t.Fatalf("expected 3 tickets after valid signed claim, got %d", len(tickets))
	}

	// 8. Promoter stats endpoint reflects the paid order.
	resp, statsBody := doJSON(t, ownerClient, ts.URL+"/party/api/"+strconv.FormatInt(party.ID, 10)+"/coupons/stats", http.MethodGet, "", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(statsBody), `"tickets_sold":3`) {
		t.Fatalf("unexpected coupon stats: %d %s", resp.StatusCode, statsBody)
	}

	// 9. Recovery endpoint sends recovery email for confirmed orders.
	recResp := formPost(t, guestClient, ts.URL+"/tickets/recover", url.Values{"email": {"visitante@example.com"}, "csrf_token": {guestCSRF}})
	_ = recResp.Body.Close()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && spy.count() < 2 {
		time.Sleep(25 * time.Millisecond)
	}
	if spy.count() < 2 {
		t.Fatalf("expected recovery email to be sent, count=%d", spy.count())
	}
	_ = io.Discard
	_ = payment.ErrInvalidPayer
}
