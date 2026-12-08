package handlers

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/muriloscolari/attendancemanager/api/internal/auth"
	"github.com/muriloscolari/attendancemanager/api/internal/mailer"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
	"github.com/muriloscolari/attendancemanager/api/internal/repository"
	"github.com/muriloscolari/attendancemanager/api/internal/web"
)

const maxEmailInviteAttachments = 10

func formatCentsBRL(cents int64) string {
	return "R$ " + strings.ReplaceAll(fmt.Sprintf("%.2f", float64(cents)/100.0), ".", ",")
}

func formatCentsDecimal(cents int64) string {
	return strings.ReplaceAll(fmt.Sprintf("%.2f", float64(cents)/100.0), ".", ",")
}

func (s *Server) publicBaseURL(r *http.Request) string {
	if s.Cfg.PublicBaseURL != "" {
		return s.Cfg.PublicBaseURL
	}
	if r == nil {
		return ""
	}
	scheme := "https"
	if r.TLS == nil && !strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "http"
	}
	if r.Host == "" {
		return ""
	}
	return scheme + "://" + r.Host
}

func orderManageCookieName(publicToken string) string {
	return "entriq_om_" + publicToken
}

func (s *Server) setOrderManageCookie(w http.ResponseWriter, order *models.TicketOrder) {
	if order == nil || order.ManageToken == nil || *order.ManageToken == "" {
		return
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // flags explicitly configured
		Name:     orderManageCookieName(order.PublicToken),
		Value:    *order.ManageToken,
		Path:     "/",
		MaxAge:   30 * 24 * 60 * 60,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.Cfg.SessionCookieSecure,
	})
}

func (s *Server) hasOrderManageAccess(r *http.Request, order models.TicketOrder) bool {
	if u := auth.UserFromContext(r.Context()); u != nil && order.BuyerUserID != nil && u.ID == *order.BuyerUserID {
		return true
	}
	if order.ManageToken == nil || *order.ManageToken == "" {
		return false
	}
	c, err := r.Cookie(orderManageCookieName(order.PublicToken))
	if err != nil || c.Value == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(*order.ManageToken)) == 1
}

func (s *Server) signClaimToken(orderPublicToken, buyerEmail string) string {
	mac := hmac.New(sha256.New, []byte(s.Cfg.SecretKey))
	mac.Write([]byte("claim:" + orderPublicToken + ":" + strings.ToLower(strings.TrimSpace(buyerEmail))))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) verifyClaimToken(orderPublicToken, buyerEmail, sig string) bool {
	if sig == "" || buyerEmail == "" {
		return false
	}
	expected := s.signClaimToken(orderPublicToken, buyerEmail)
	return subtle.ConstantTimeCompare([]byte(sig), []byte(expected)) == 1
}

func parseMixedCartSubmission(
	r *http.Request,
	tiers []models.TicketTierStatus,
	fallbackName string,
) ([]repository.CartItemInput, string) {
	hasTierFields := false
	for _, t := range tiers {
		if r.FormValue(fmt.Sprintf("tier_qty_%d", t.ID)) != "" {
			hasTierFields = true
			break
		}
	}

	if len(tiers) == 0 {
		_, names, msg := parseTicketNames(r, fallbackName)
		if msg != "" {
			return nil, msg
		}
		return []repository.CartItemInput{{TierID: nil, Names: names}}, ""
	}
	if !hasTierFields {
		return nil, "Selecione pelo menos 1 ingresso para continuar."
	}

	var items []repository.CartItemInput
	totalQty := 0
	for _, t := range tiers {
		rawQty := strings.TrimSpace(r.FormValue(fmt.Sprintf("tier_qty_%d", t.ID)))
		if rawQty == "" {
			continue
		}
		qty, err := strconv.Atoi(rawQty)
		if err != nil || qty < 0 {
			return nil, "Quantidade inválida para o lote " + t.Name + "."
		}
		if qty == 0 {
			continue
		}
		if qty > maxTicketsPerOrder || totalQty > maxTicketsPerOrder-qty {
			return nil, fmt.Sprintf("Máximo de %d ingressos por compra.", maxTicketsPerOrder)
		}
		totalQty += qty
		names := make([]string, 0, qty)
		for i := 1; i <= qty; i++ {
			name := strings.TrimSpace(r.FormValue(fmt.Sprintf("tier_%d_guest_name_%d", t.ID, i)))
			if name == "" && totalQty == qty && i == 1 {
				name = fallbackName
			}
			if name == "" {
				return nil, fmt.Sprintf("Informe o nome do convidado %d para %s.", i, t.Name)
			}
			if len(name) > 100 {
				return nil, fmt.Sprintf("O nome do convidado %d em %s deve ter até 100 caracteres.", i, t.Name)
			}
			names = append(names, name)
		}
		tid := t.ID
		items = append(items, repository.CartItemInput{TierID: &tid, Names: names})
	}

	if totalQty == 0 {
		return nil, "Selecione pelo menos 1 ingresso para continuar."
	}
	return items, ""
}

func (s *Server) handleValidateCoupon(w http.ResponseWriter, r *http.Request) {
	partyID, err := strconv.ParseInt(chi.URLParam(r, "partyID"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	party, err := s.Repo.GetPartyByID(r.Context(), partyID)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	var req struct {
		Code           string `json:"code"`
		LegacyQuantity int    `json:"legacy_quantity"`
		Items          []struct {
			TierID   int64 `json:"tier_id"`
			Quantity int   `json:"quantity"`
		} `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "JSON inválido."})
		return
	}

	now := time.Now().UTC()
	tiers, err := s.Repo.ListTicketTiersWithStatus(r.Context(), party.ID, now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao consultar lotes."})
		return
	}
	tierMap := make(map[int64]models.TicketTierStatus, len(tiers))
	for _, t := range tiers {
		tierMap[t.ID] = t
	}

	subtotalByTier := make(map[int64]int64)
	var legacySubtotal, subtotalCents int64
	if len(tiers) == 0 || len(req.Items) == 0 {
		q := req.LegacyQuantity
		if q < 0 {
			q = 0
		}
		if q > maxTicketsPerOrder {
			q = maxTicketsPerOrder
		}
		legacySubtotal = party.TicketPriceCents * int64(q)
		subtotalCents = legacySubtotal
	} else {
		for _, it := range req.Items {
			if it.Quantity <= 0 {
				continue
			}
			q := it.Quantity
			if q > maxTicketsPerOrder {
				q = maxTicketsPerOrder
			}
			if t, ok := tierMap[it.TierID]; ok {
				sub := t.PriceCents * int64(q)
				subtotalByTier[it.TierID] += sub
				subtotalCents += sub
			}
		}
	}

	code := repository.NormalizeCouponCode(req.Code)
	if code == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"valid":            false,
			"message":          "Informe um código de cupom.",
			"subtotal_cents":   subtotalCents,
			"discount_cents":   0,
			"total_cents":      subtotalCents,
			"subtotal_display": formatCentsBRL(subtotalCents),
			"discount_display": formatCentsBRL(0),
			"total_display":    formatCentsBRL(subtotalCents),
		})
		return
	}

	coupon, err := s.Repo.GetPromoCouponByCode(r.Context(), party.ID, code)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"valid":            false,
			"message":          "Cupom não encontrado para este evento.",
			"subtotal_cents":   subtotalCents,
			"discount_cents":   0,
			"total_cents":      subtotalCents,
			"subtotal_display": formatCentsBRL(subtotalCents),
			"discount_display": formatCentsBRL(0),
			"total_display":    formatCentsBRL(subtotalCents),
		})
		return
	}

	disc, err := repository.ValidateCouponForSubtotal(coupon, subtotalByTier, legacySubtotal, now)
	if err != nil {
		msg := "Cupom inválido ou expirado."
		switch {
		case errors.Is(err, repository.ErrCouponUsageExceeded):
			msg = "Este cupom atingiu o limite máximo de usos."
		case errors.Is(err, repository.ErrCouponNotApplicable):
			msg = "Este cupom não se aplica aos lotes selecionados."
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"valid":            false,
			"message":          msg,
			"subtotal_cents":   subtotalCents,
			"discount_cents":   0,
			"total_cents":      subtotalCents,
			"subtotal_display": formatCentsBRL(subtotalCents),
			"discount_display": formatCentsBRL(0),
			"total_display":    formatCentsBRL(subtotalCents),
		})
		return
	}

	totalCents := subtotalCents - disc
	writeJSON(w, http.StatusOK, map[string]any{
		"valid":            true,
		"code":             coupon.Code,
		"promoter_name":    derefString(coupon.PromoterName),
		"discount_type":    coupon.DiscountType,
		"discount_value":   coupon.DiscountVal,
		"subtotal_cents":   subtotalCents,
		"discount_cents":   disc,
		"total_cents":      totalCents,
		"subtotal_display": formatCentsBRL(subtotalCents),
		"discount_display": formatCentsBRL(disc),
		"total_display":    formatCentsBRL(totalCents),
		"message":          "Cupom aplicado!",
	})
}

func (s *Server) dispatchOrderEmailAsync(orderID int64, baseURL string) {
	if s.Mailer == nil || !s.Mailer.Enabled() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := s.sendOrderConfirmationEmail(ctx, orderID, baseURL); err != nil {
			slog.Warn("order confirmation email failed", "order_id", orderID, "err", err)
		}
	}()
}

func (s *Server) sendOrderConfirmationEmail(ctx context.Context, orderID int64, baseURL string) error {
	if s.Mailer == nil || !s.Mailer.Enabled() {
		return nil
	}
	claimed, err := s.Repo.ClaimOrderEmailSend(ctx, orderID)
	if err != nil || !claimed {
		return err
	}

	order, err := s.Repo.GetTicketOrderByID(ctx, orderID)
	if err != nil {
		_ = s.Repo.ResetOrderEmailSend(ctx, orderID)
		return err
	}
	toEmail := derefString(order.BuyerEmail)
	buyerName := derefString(order.BuyerName)
	if toEmail == "" && order.BuyerUserID != nil {
		if u, uErr := s.Repo.GetUserByID(ctx, *order.BuyerUserID); uErr == nil {
			toEmail = u.Email
			if buyerName == "" {
				buyerName = u.DisplayName()
			}
		}
	}
	if toEmail == "" {
		return nil
	}

	party, err := s.Repo.GetPartyByID(ctx, order.PartyID)
	if err != nil {
		_ = s.Repo.ResetOrderEmailSend(ctx, orderID)
		return err
	}
	guests, _ := s.Repo.ListGuestsByOrderID(ctx, order.ID)
	items, _ := s.Repo.ListTicketOrderItems(ctx, order.ID)

	var emailItems []mailer.OrderEmailItem
	for _, it := range items {
		emailItems = append(emailItems, mailer.OrderEmailItem{
			Label:    it.TierNameSnapshot,
			Quantity: it.Quantity,
			PriceBRL: formatCentsBRL(it.UnitPriceCents * int64(it.Quantity)),
		})
	}
	var emailGuests []mailer.OrderEmailGuest
	for _, g := range guests {
		emailGuests = append(emailGuests, mailer.OrderEmailGuest{
			Name:      g.Name,
			TierLabel: derefString(g.TicketTierName),
		})
	}

	var attachments []mailer.Attachment
	if len(guests) > 0 && len(guests) <= maxEmailInviteAttachments && s.Media != nil {
		logoBytes := s.loadPartyLogoBytes(ctx, party)
		for idx, g := range guests {
			pngBytes, rErr := s.Media.RenderInviteWithTier(ctx, g.QRHash, g.Name, party.Name, party.InviteFont, derefString(g.TicketTierName), logoBytes)
			if rErr != nil {
				slog.Warn("failed to render invite attachment", "guest_id", g.ID, "err", rErr)
				continue
			}
			attachments = append(attachments, mailer.Attachment{
				Filename:    fmt.Sprintf("ingresso_%d_%s.png", idx+1, strings.ReplaceAll(g.Name, " ", "_")),
				ContentType: "image/png",
				Content:     pngBytes,
			})
		}
	}

	orderURL := strings.TrimRight(baseURL, "/") + "/show_ticket_order/" + order.PublicToken
	claimURL := ""
	if order.BuyerUserID == nil && s.Cfg.SecretKey != "" {
		sig := s.signClaimToken(order.PublicToken, toEmail)
		claimURL = strings.TrimRight(baseURL, "/") + "/tickets/claim/" + order.PublicToken + "?sig=" + url.QueryEscape(sig)
	}

	partyDate := party.FormattedDate()
	if partyDate != "" && party.FormattedTime() != "" {
		partyDate += " às " + party.FormattedTime()
	}
	subject, htmlBody, textBody, err := mailer.RenderOrderConfirmationEmail(mailer.OrderEmailData{
		BuyerName:         buyerName,
		PartyName:         party.Name,
		PartyDate:         partyDate,
		PartyLocation:     derefString(party.Location),
		TotalBRL:          formatCentsBRL(order.TotalPriceCents),
		OrderURL:          orderURL,
		ClaimURL:          claimURL,
		AttachmentsCount:  len(attachments),
		TotalTicketsCount: len(guests),
		Items:             emailItems,
		Guests:            emailGuests,
	})
	if err != nil {
		_ = s.Repo.ResetOrderEmailSend(ctx, orderID)
		return err
	}

	if err := s.Mailer.Send(ctx, mailer.Message{
		To:          toEmail,
		Subject:     subject,
		HTML:        htmlBody,
		Text:        textBody,
		Attachments: attachments,
	}); err != nil {
		_ = s.Repo.ResetOrderEmailSend(ctx, orderID)
		return err
	}
	return nil
}

func (s *Server) handleResendOrderEmail(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "orderToken")
	order, err := s.Repo.GetTicketOrderByPublicToken(r.Context(), token)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if order.PaymentStatus != "paid" && order.PaymentStatus != "not_applicable" {
		web.AddFlash(w, "warning", "O pagamento ainda precisa ser confirmado antes de enviar os ingressos.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/show_ticket_order/"+order.PublicToken, http.StatusFound) //nolint:gosec // fixed local prefix
		return
	}
	if s.Mailer == nil || !s.Mailer.Enabled() {
		web.AddFlash(w, "info", "Envio de e-mail não está configurado neste servidor. Baixe seus ingressos diretamente abaixo.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/show_ticket_order/"+order.PublicToken, http.StatusFound) //nolint:gosec // fixed local prefix
		return
	}
	_ = s.Repo.ResetOrderEmailSend(r.Context(), order.ID)
	if err := s.sendOrderConfirmationEmail(r.Context(), order.ID, s.publicBaseURL(r)); err != nil {
		slog.Warn("manual resend order email failed", "order_id", order.ID, "err", err)
		web.AddFlash(w, "danger", "Não foi possível reenviar o e-mail agora. Tente novamente em instantes.", s.Cfg.SessionCookieSecure)
	} else {
		web.AddFlash(w, "success", "Ingressos reenviados para o e-mail do pedido!", s.Cfg.SessionCookieSecure)
	}
	http.Redirect(w, r, "/show_ticket_order/"+order.PublicToken, http.StatusFound) //nolint:gosec // fixed local prefix
}

func (s *Server) handleRecoverTickets(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.Renderer.Render(w, r, "recover_tickets.html", map[string]any{})
		return
	}
	if !s.verifyTurnstile(r) {
		web.AddFlash(w, "danger", "Falha na verificação anti-bot. Tente novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/tickets/recover", http.StatusFound)
		return
	}
	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	if email == "" || !strings.Contains(email, "@") {
		web.AddFlash(w, "danger", "Informe um endereço de e-mail válido.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/tickets/recover", http.StatusFound)
		return
	}

	if s.Mailer != nil && s.Mailer.Enabled() {
		orders, err := s.Repo.ListConfirmedOrdersByEmail(r.Context(), email)
		if err == nil && len(orders) > 0 {
			base := s.publicBaseURL(r)
			links := make([]mailer.RecoveryOrderLink, 0, len(orders))
			for _, rec := range orders {
				evDate := ""
				if rec.EventDate != nil {
					evDate = rec.EventDate.Format("02/01/2006")
				}
				links = append(links, mailer.RecoveryOrderLink{
					PartyName: rec.PartyName,
					EventDate: evDate,
					Quantity:  rec.Order.Quantity,
					TotalBRL:  formatCentsBRL(rec.Order.TotalPriceCents),
					OrderURL:  base + "/show_ticket_order/" + rec.Order.PublicToken,
				})
			}
			subj, htmlBody, textBody, renderErr := mailer.RenderRecoveryEmail(mailer.RecoveryEmailData{Orders: links})
			if renderErr == nil {
				s.sendRecoveryEmailAsync(email, subj, htmlBody, textBody)
			}
		}
	}

	web.AddFlash(w, "success", "Se encontrarmos pedidos confirmados para este e-mail, enviaremos os links de acesso em instantes.", s.Cfg.SessionCookieSecure)
	http.Redirect(w, r, "/tickets/recover", http.StatusFound)
}

func (s *Server) sendRecoveryEmailAsync(to, subj, htmlBody, textBody string) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if sendErr := s.Mailer.Send(ctx, mailer.Message{To: to, Subject: subj, HTML: htmlBody, Text: textBody}); sendErr != nil {
			slog.Warn("recovery email failed", "err", sendErr)
		}
	}()
}

func (s *Server) handleClaimOrder(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		http.Redirect(w, r, "/auth/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound) //nolint:gosec // sanitized next
		return
	}
	token := chi.URLParam(r, "orderToken")
	order, err := s.Repo.GetTicketOrderByPublicToken(r.Context(), token)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	sig := r.URL.Query().Get("sig")
	if !s.verifyClaimToken(order.PublicToken, derefString(order.BuyerEmail), sig) {
		web.AddFlash(w, "danger", "Link de vinculação inválido ou expirado.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/my_invitations", http.StatusFound)
		return
	}
	claimed, err := s.Repo.ClaimSingleOrderForUser(r.Context(), order.ID, user.ID)
	if err != nil {
		http.Error(w, "Erro ao vincular pedido", http.StatusInternalServerError)
		return
	}
	if claimed {
		web.AddFlash(w, "success", "Pedido vinculado à sua conta! Seus ingressos já estão em Meus Convites.", s.Cfg.SessionCookieSecure)
	} else {
		web.AddFlash(w, "info", "Este pedido já estava vinculado a uma conta.", s.Cfg.SessionCookieSecure)
	}
	http.Redirect(w, r, "/my_invitations", http.StatusFound)
}
