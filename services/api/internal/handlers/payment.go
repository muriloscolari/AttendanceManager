package handlers

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/muriloscolari/attendancemanager/api/internal/auth"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
	"github.com/muriloscolari/attendancemanager/api/internal/payment"
	"github.com/muriloscolari/attendancemanager/api/internal/repository"
	"github.com/muriloscolari/attendancemanager/api/internal/security"
	"github.com/muriloscolari/attendancemanager/api/internal/web"
)

const mpOAuthCookieName = "mp_oauth_ctx"

type mpOAuthContext struct {
	State        string `json:"state"`
	CodeVerifier string `json:"code_verifier"`
	UserID       int64  `json:"user_id"`
	Next         string `json:"next"`
	CreatedAt    int64  `json:"created_at"`
}

func derefString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func randomURLToken(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func publicPaymentIdentifier(g models.Guest) string {
	if g.PaymentToken != nil && *g.PaymentToken != "" {
		return *g.PaymentToken
	}
	if g.PaymentChargeID != nil && *g.PaymentChargeID != "" {
		return *g.PaymentChargeID
	}
	return ""
}

func isPixExpired(g models.Guest) bool {
	now := time.Now().UTC()
	if g.PixExpiresAt != nil {
		return !now.Before(g.PixExpiresAt.UTC())
	}
	if g.PixCreatedAt != nil {
		return !now.Before(g.PixCreatedAt.UTC().Add(time.Hour))
	}
	return false
}

func isOrderPixExpired(o models.TicketOrder) bool {
	now := time.Now().UTC()
	if o.PixExpiresAt != nil {
		return !now.Before(o.PixExpiresAt.UTC())
	}
	if o.PixCreatedAt != nil {
		return !now.Before(o.PixCreatedAt.UTC().Add(time.Hour))
	}
	return false
}

func (s *Server) savePixQRBase64(r *http.Request, b64, chargeID string) (string, error) {
	if idx := strings.Index(b64, ","); idx != -1 {
		b64 = b64[idx+1:]
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return "", err
	}
	safeID := filepath.Base(chargeID)
	filename := fmt.Sprintf("pix_%s.png", safeID)
	key := s.Cfg.PaymentQRCodesFolder + "/" + filename
	if err := s.Storage.Upload(r.Context(), key, data, "image/png"); err != nil {
		return "", err
	}
	return filename, nil
}

func (s *Server) feeBreakdown(netCents int64, provider string) payment.FeeBreakdown {
	if provider == "" {
		provider = s.Cfg.PaymentProvider
	}
	if provider != "mercadopago" {
		return payment.FeeBreakdown{NetCents: netCents, TotalChargeCents: netCents}
	}
	return payment.CalculateMercadoPagoBreakdown(netCents, s.Cfg.MercadoPagoPlatformFeePercent, s.Cfg.MercadoPagoPixFeePercent)
}

func (s *Server) guestToMap(r *http.Request, g models.Guest, p models.Party) map[string]any {
	var pixURL string
	if g.PixQRCodeFilename != nil && *g.PixQRCodeFilename != "" {
		key := s.Cfg.PaymentQRCodesFolder + "/" + filepath.Base(*g.PixQRCodeFilename)
		if data, _, err := s.Storage.Get(r.Context(), key); err == nil {
			pixURL = "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)
		} else if pre, err := s.Storage.PresignedURL(r.Context(), key, time.Hour); err == nil {
			pixURL = pre
		}
	}
	emv := ""
	if g.PixEMVCode != nil {
		emv = *g.PixEMVCode
	}
	chargeID := ""
	if g.PaymentChargeID != nil {
		chargeID = *g.PaymentChargeID
	}
	payToken := ""
	if g.PaymentToken != nil {
		payToken = *g.PaymentToken
	}
	ticketURL := ""
	if g.PaymentTicketURL != nil {
		ticketURL = *g.PaymentTicketURL
	}
	purchaseLink := ""
	if g.PurchaseLinkID != nil {
		purchaseLink = *g.PurchaseLinkID
	}
	var purchasedBy int64
	if g.PurchasedByUserID != nil {
		purchasedBy = *g.PurchasedByUserID
	}

	netCents := p.TicketPriceCents
	if g.PurchasePriceCents != nil {
		netCents = *g.PurchasePriceCents
	}
	bd := s.feeBreakdown(netCents, g.PaymentProvider)

	return map[string]any{
		"id":                   g.ID,
		"name":                 g.Name,
		"SafeName":             strings.ReplaceAll(g.Name, " ", "_"),
		"qr_hash":              g.QRHash,
		"qr_image_url":         fmt.Sprintf("/party/qr/%s.png", g.QRHash),
		"pix_qr_code_url":      pixURL,
		"pix_emv_code":         emv,
		"payment_status":       g.PaymentStatus,
		"payment_provider":     g.PaymentProvider,
		"payment_charge_id":    chargeID,
		"payment_token":        payToken,
		"payment_ticket_url":   ticketURL,
		"purchase_link_id":     purchaseLink,
		"purchased_by_user_id": purchasedBy,
		"party_id":             g.PartyID,
		"ticket_tier_name":     derefString(g.TicketTierName),
		"net_price_display":    formatCentsDecimal(bd.NetCents),
		"service_fee_display":  formatCentsDecimal(bd.ServiceFeeCents),
		"total_charge_display": formatCentsDecimal(bd.TotalChargeCents),
		"has_service_fee":      bd.ServiceFeeCents > 0,
		"party":                partyToMap(p),
	}
}

func (s *Server) getValidMPAccessToken(ctx context.Context, account *models.MercadoPagoAccount, forceRefresh bool) (string, error) {
	if account == nil || !account.IsActive {
		return "", &payment.GatewayError{Kind: payment.ErrAccountNotLinked, Msg: "O organizador desta festa ainda não vinculou uma conta Mercado Pago."}
	}
	if !forceRefresh && account.TokenExpiresAt.UTC().After(time.Now().UTC().Add(7*24*time.Hour)) {
		return security.DecryptSecret(s.Cfg.TokenEncryptionKey, account.AccessTokenEncrypted)
	}
	res, err, _ := s.mpRefreshGroup.Do(strconv.FormatInt(account.ID, 10), func() (any, error) {
		// Re-check latest persisted state without holding a DB transaction or row lock across HTTP I/O.
		latest, getErr := s.Repo.GetMercadoPagoAccountByID(ctx, account.ID)
		if getErr != nil {
			return "", getErr
		}
		if !latest.IsActive {
			return "", repository.ErrNotFound
		}
		if (!forceRefresh && latest.TokenExpiresAt.UTC().After(time.Now().UTC().Add(7*24*time.Hour))) ||
			(forceRefresh && latest.AccessTokenEncrypted != account.AccessTokenEncrypted) {
			return security.DecryptSecret(s.Cfg.TokenEncryptionKey, latest.AccessTokenEncrypted)
		}

		currentRefresh, decErr := security.DecryptSecret(s.Cfg.TokenEncryptionKey, latest.RefreshTokenEncrypted)
		if decErr != nil {
			return "", decErr
		}
		tok, statusCode, refErr := s.MercadoPago.RefreshToken(ctx, currentRefresh)
		if refErr != nil {
			if statusCode == http.StatusBadRequest || statusCode == http.StatusUnauthorized {
				_ = s.Repo.DeactivateMercadoPagoAccountByID(ctx, latest.ID)
			}
			return "", refErr
		}
		newRefresh := tok.RefreshToken
		if newRefresh == "" {
			newRefresh = currentRefresh
		}
		encAccess, err1 := security.EncryptSecret(s.Cfg.TokenEncryptionKey, tok.AccessToken)
		if err1 != nil {
			return "", err1
		}
		encRefresh, err2 := security.EncryptSecret(s.Cfg.TokenEncryptionKey, newRefresh)
		if err2 != nil {
			return "", err2
		}
		expiresIn := tok.ExpiresIn
		if expiresIn <= 0 {
			expiresIn = 15552000
		}
		var scopePtr *string
		if tok.Scope != "" {
			sc := tok.Scope
			scopePtr = &sc
		}
		expiresAt := time.Now().UTC().Add(time.Duration(expiresIn) * time.Second)
		if updErr := s.Repo.UpdateMercadoPagoTokens(ctx, latest.ID, encAccess, encRefresh, expiresAt, scopePtr, tok.LiveMode); updErr != nil {
			return "", updErr
		}
		return tok.AccessToken, nil
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return "", &payment.GatewayError{Kind: payment.ErrAccountNotLinked, Msg: "Conta Mercado Pago do organizador está desconectada ou inativa."}
		}
		return "", err
	}
	refreshedAccess, _ := res.(string)
	return refreshedAccess, nil
}

func (s *Server) createPixForActiveProvider(
	ctx context.Context,
	party models.Party,
	guest models.Guest,
	payer payment.PayerInput,
	cellphone string,
	idempotencyKey string,
) (repository.PaymentChargeParams, string, error) {
	if s.Cfg.PaymentProvider == "mercadopago" {
		account, err := s.Repo.GetMercadoPagoAccountByUserID(ctx, party.UserID)
		if err != nil || !account.IsActive {
			return repository.PaymentChargeParams{}, "", &payment.GatewayError{
				Kind: payment.ErrAccountNotLinked,
				Msg:  "O organizador desta festa ainda não conectou sua conta do Mercado Pago para receber pagamentos.",
			}
		}
		accessToken, err := s.getValidMPAccessToken(ctx, account, false)
		if err != nil {
			return repository.PaymentChargeParams{}, "", err
		}
		res, statusCode, err := s.MercadoPago.CreatePixCharge(ctx, account, accessToken, party, guest, payer, idempotencyKey)
		if statusCode == http.StatusUnauthorized {
			if accessToken, err = s.getValidMPAccessToken(ctx, account, true); err == nil {
				res, _, err = s.MercadoPago.CreatePixCharge(ctx, account, accessToken, party, guest, payer, idempotencyKey)
			}
		}
		if err != nil {
			return repository.PaymentChargeParams{}, "", err
		}
		bd := s.feeBreakdown(party.TicketPriceCents, "mercadopago")
		return repository.PaymentChargeParams{
			Provider:         "mercadopago",
			ChargeID:         res.ChargeID,
			PaymentToken:     randomURLToken(24),
			EMVCode:          res.EMVCode,
			ExpiresAt:        res.ExpiresAt,
			TicketURL:        res.TicketURL,
			IdempotencyKey:   res.IdempotencyKey,
			PriceCents:       party.TicketPriceCents,
			ServiceFeeCents:  bd.ServiceFeeCents,
			PlatformFeeCents: bd.PlatformFeeCents,
			PixFeeCents:      bd.PixFeeCents,
		}, res.QRCodeBase64, nil
	}

	charge, err := s.Abacate.CreateCharge(ctx, party.TicketPriceCents, fmt.Sprintf("Ingresso %s - %s", party.Name, guest.Name), &payment.CustomerInfo{
		Name:      payer.Name,
		Email:     payer.Email,
		TaxID:     payer.TaxID,
		Cellphone: cellphone,
	})
	if err != nil {
		return repository.PaymentChargeParams{}, "", err
	}
	exp := time.Now().UTC().Add(time.Hour)
	return repository.PaymentChargeParams{
		Provider:     "abacatepay",
		ChargeID:     charge.ID,
		PaymentToken: randomURLToken(24),
		EMVCode:      charge.BRCode,
		ExpiresAt:    &exp,
		PriceCents:   party.TicketPriceCents,
	}, charge.BRCodeBase64, nil
}

func (s *Server) checkProviderStatus(ctx context.Context, party models.Party, guest models.Guest) (payment.PaymentStatusResult, error) {
	if guest.PaymentChargeID == nil || *guest.PaymentChargeID == "" {
		return payment.PaymentStatusResult{Status: "PENDING"}, nil
	}
	if guest.PaymentProvider == "mercadopago" {
		account, err := s.Repo.GetMercadoPagoAccountByUserID(ctx, party.UserID)
		if err != nil || !account.IsActive {
			return payment.PaymentStatusResult{}, &payment.GatewayError{
				Kind: payment.ErrAccountNotLinked,
				Msg:  "Conta Mercado Pago do organizador inativa.",
			}
		}
		accessToken, err := s.getValidMPAccessToken(ctx, account, false)
		if err != nil {
			return payment.PaymentStatusResult{}, err
		}
		data, statusCode, err := s.MercadoPago.FetchPayment(ctx, accessToken, *guest.PaymentChargeID)
		if statusCode == http.StatusUnauthorized {
			if accessToken, err = s.getValidMPAccessToken(ctx, account, true); err == nil {
				data, _, err = s.MercadoPago.FetchPayment(ctx, accessToken, *guest.PaymentChargeID)
			}
		}
		if err != nil {
			return payment.PaymentStatusResult{}, err
		}
		return s.MercadoPago.ValidatePaymentInvariants(account, party, guest, data)
	}

	data, err := s.Abacate.CheckStatus(ctx, *guest.PaymentChargeID)
	if err != nil {
		return payment.PaymentStatusResult{}, err
	}
	st := strings.ToUpper(data.Status)
	switch st {
	case "PAID", "APPROVED":
		expectedCents := party.TicketPriceCents
		if guest.PurchasePriceCents != nil && *guest.PurchasePriceCents > 0 {
			expectedCents = *guest.PurchasePriceCents
		}
		if expectedCents > 0 && (data.Amount == nil || *data.Amount < expectedCents) {
			return payment.PaymentStatusResult{}, &payment.GatewayError{
				Kind: payment.ErrPaymentMismatch,
				Msg:  "Valor pago no provedor diverge do valor esperado.",
			}
		}
		return payment.PaymentStatusResult{Status: "PAID", RawStatus: st, AmountCents: data.Amount}, nil
	case "EXPIRED", "CANCELLED":
		return payment.PaymentStatusResult{Status: "EXPIRED", RawStatus: st, AmountCents: data.Amount}, nil
	default:
		return payment.PaymentStatusResult{Status: st, RawStatus: st}, nil
	}
}

func (s *Server) applyStatusTransition(ctx context.Context, guest models.Guest, party models.Party, res payment.PaymentStatusResult) (string, error) {
	switch res.Status {
	case "PAID":
		changed, err := s.Repo.MarkGuestPaid(ctx, guest.ID, party.TicketPriceCents)
		if err != nil {
			return "", err
		}
		if guest.PixQRCodeFilename != nil && *guest.PixQRCodeFilename != "" {
			_ = s.Storage.Delete(ctx, s.Cfg.PaymentQRCodesFolder+"/"+filepath.Base(*guest.PixQRCodeFilename))
		}
		if changed {
			return "PAID_NEW", nil
		}
		return "PAID_EXISTING", nil
	case "REFUNDED":
		if err := s.Repo.MarkGuestRefunded(ctx, guest.ID); err != nil {
			return "", err
		}
		return "REFUNDED", nil
	case "EXPIRED", "FAILED":
		if guest.PaymentStatus == "pending" || guest.PaymentStatus == "pending_owner_invite" {
			_ = s.Repo.MarkGuestPaymentFailed(ctx, guest.ID)
		}
		return "EXPIRED", nil
	default:
		return res.Status, nil
	}
}

// ==============================================================================
// OAUTH 2.0 + PKCE — VÍNCULO DE CONTA MERCADO PAGO DO ORGANIZADOR
// ==============================================================================

func (s *Server) signOAuthCookie(ctxData mpOAuthContext) (string, error) {
	raw, err := json.Marshal(ctxData)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, []byte(s.Cfg.SecretKey))
	mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payload + "." + sig, nil
}

func (s *Server) verifyOAuthCookie(cookieVal string) (mpOAuthContext, bool) {
	parts := strings.SplitN(cookieVal, ".", 2)
	if len(parts) != 2 {
		return mpOAuthContext{}, false
	}
	mac := hmac.New(sha256.New, []byte(s.Cfg.SecretKey))
	mac.Write([]byte(parts[0]))
	expectedSig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expectedSig), []byte(parts[1])) {
		return mpOAuthContext{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return mpOAuthContext{}, false
	}
	var out mpOAuthContext
	if err := json.Unmarshal(raw, &out); err != nil {
		return mpOAuthContext{}, false
	}
	return out, true
}

func (s *Server) handleMercadoPagoConnect(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	nextTarget := security.SafeRedirectTarget(r.URL.Query().Get("next"), r.Host, "/dashboard")
	if !s.MercadoPago.IsOAuthConfigured() {
		web.AddFlash(w, "warning", "A integração com o Mercado Pago ainda não está configurada neste ambiente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, nextTarget, http.StatusFound) //nolint:gosec // sanitized by SafeRedirectTarget
		return
	}

	state := randomURLToken(32)
	verifier, challenge, err := payment.GeneratePKCEPair()
	if err != nil {
		web.AddFlash(w, "danger", "Erro ao iniciar autorização com o Mercado Pago.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, nextTarget, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}

	cookieVal, err := s.signOAuthCookie(mpOAuthContext{
		State:        state,
		CodeVerifier: verifier,
		UserID:       user.ID,
		Next:         nextTarget,
		CreatedAt:    time.Now().Unix(),
	})
	if err != nil {
		web.AddFlash(w, "danger", "Erro ao iniciar sessão OAuth.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, nextTarget, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}

	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure/HttpOnly/SameSite set below
		Name:     mpOAuthCookieName,
		Value:    cookieVal,
		Path:     "/",
		MaxAge:   600,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.Cfg.SessionCookieSecure,
	})

	authURL, err := s.MercadoPago.BuildAuthorizationURL(state, challenge)
	if err != nil {
		web.AddFlash(w, "danger", "Falha ao montar URL de autorização do Mercado Pago.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, nextTarget, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}
	http.Redirect(w, r, authURL, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
}

func (s *Server) handleMercadoPagoCallback(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	fallback := "/dashboard"

	cookie, err := r.Cookie(mpOAuthCookieName)
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // cookie flags are set explicitly
		Name:     mpOAuthCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.Cfg.SessionCookieSecure,
	})
	if err != nil || cookie.Value == "" {
		web.AddFlash(w, "danger", "Sessão de autorização inválida ou expirada. Tente conectar novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, fallback, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}

	oauthCtx, ok := s.verifyOAuthCookie(cookie.Value)
	if !ok {
		web.AddFlash(w, "danger", "Sessão de autorização inválida ou expirada. Tente conectar novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, fallback, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}
	nextTarget := security.SafeRedirectTarget(oauthCtx.Next, r.Host, fallback)

	if errParam := strings.TrimSpace(r.URL.Query().Get("error")); errParam != "" {
		web.AddFlash(w, "warning", "Autorização no Mercado Pago cancelada ou negada.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, nextTarget, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}

	if oauthCtx.UserID != user.ID {
		web.AddFlash(w, "danger", "Sessão de usuário divergente na autorização OAuth.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, fallback, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}
	if time.Now().Unix()-oauthCtx.CreatedAt > 600 {
		web.AddFlash(w, "warning", "O tempo para concluir a autorização expirou (10 minutos). Tente novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, nextTarget, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}

	returnedState := r.URL.Query().Get("state")
	if oauthCtx.State == "" || returnedState == "" || !hmac.Equal([]byte(oauthCtx.State), []byte(returnedState)) {
		web.AddFlash(w, "danger", "Validação de segurança (state) falhou. Tente conectar novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, nextTarget, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}

	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		web.AddFlash(w, "danger", "Código de autorização do Mercado Pago não foi recebido.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, nextTarget, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}

	tok, err := s.MercadoPago.ExchangeCodeForTokens(r.Context(), code, oauthCtx.CodeVerifier)
	if err != nil {
		web.AddFlash(w, "danger", "Não foi possível concluir o vínculo com o Mercado Pago. Tente novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, nextTarget, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}
	mpUserID := payment.AnyToString(tok.UserID)

	if existingOther, err := s.Repo.GetMercadoPagoAccountByMPUserID(r.Context(), mpUserID); err == nil && existingOther.UserID != user.ID {
		web.AddFlash(w, "danger", "Esta conta do Mercado Pago já está vinculada a outro usuário da Entriq. Desvincule-a primeiro.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, nextTarget, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}

	profile := s.MercadoPago.FetchSellerProfile(r.Context(), tok.AccessToken)
	encAccess, err1 := security.EncryptSecret(s.Cfg.TokenEncryptionKey, tok.AccessToken)
	encRefresh, err2 := security.EncryptSecret(s.Cfg.TokenEncryptionKey, tok.RefreshToken)
	if err1 != nil || err2 != nil {
		web.AddFlash(w, "danger", "Erro ao cifrar credenciais OAuth.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, nextTarget, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}

	expiresIn := tok.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 15552000
	}
	liveMode := true
	if tok.LiveMode != nil {
		liveMode = *tok.LiveMode
	}

	var mpEmail, mpNickname, pubKey, scope *string
	if e := strings.ToLower(strings.TrimSpace(profile.Email)); e != "" {
		mpEmail = &e
	}
	if profile.Nickname != "" {
		n := profile.Nickname
		mpNickname = &n
	}
	if tok.PublicKey != "" {
		pk := tok.PublicKey
		pubKey = &pk
	}
	if tok.Scope != "" {
		sc := tok.Scope
		scope = &sc
	}

	if _, err := s.Repo.UpsertMercadoPagoAccount(r.Context(), models.MercadoPagoAccount{
		UserID:                user.ID,
		MPUserID:              mpUserID,
		MPEmail:               mpEmail,
		MPNickname:            mpNickname,
		PublicKey:             pubKey,
		AccessTokenEncrypted:  encAccess,
		RefreshTokenEncrypted: encRefresh,
		Scope:                 scope,
		LiveMode:              liveMode,
		TokenExpiresAt:        time.Now().UTC().Add(time.Duration(expiresIn) * time.Second),
		IsActive:              true,
	}); err != nil {
		web.AddFlash(w, "danger", "Não foi possível salvar o vínculo com o Mercado Pago.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, nextTarget, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}

	web.AddFlash(w, "success", "Conta Mercado Pago vinculada com sucesso! Seus pagamentos Pix cairão direto nela.", s.Cfg.SessionCookieSecure)
	http.Redirect(w, r, nextTarget, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
}

func (s *Server) handleMercadoPagoDisconnect(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	nextTarget := security.SafeRedirectTarget(r.FormValue("next"), r.Host, "/dashboard")
	deleted, err := s.Repo.DeleteMercadoPagoAccountByUserID(r.Context(), user.ID)
	if err == nil && deleted {
		web.AddFlash(w, "info", "Conta do Mercado Pago desconectada com sucesso.", s.Cfg.SessionCookieSecure)
	} else {
		web.AddFlash(w, "info", "Nenhuma conta do Mercado Pago estava vinculada.", s.Cfg.SessionCookieSecure)
	}
	http.Redirect(w, r, nextTarget, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
}

// ==============================================================================
// ROTAS DE PAGAMENTO PIX
// ==============================================================================

func (s *Server) handleRegisterGuestForPayment(w http.ResponseWriter, r *http.Request) {
	party, user, ok := s.loadAuthorizedParty(w, r, true)
	if !ok {
		return
	}
	var body struct {
		GuestName string `json:"guest_name_for_payment"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	guestName := strings.TrimSpace(body.GuestName)

	if party.TicketPriceCents <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "message": `Defina um preço para o ingresso na seção "Opções do Evento".`})
		return
	}
	if guestName == "" || len(guestName) > 100 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "message": "Nome do convidado para pagamento é obrigatório (até 100 caracteres)."})
		return
	}

	if s.Cfg.PaymentProvider == "mercadopago" {
		ownerAcc, err := s.Repo.GetMercadoPagoAccountByUserID(r.Context(), party.UserID)
		if err != nil || !ownerAcc.IsActive {
			if party.UserID == user.ID {
				connectURL := "/integrations/mercadopago/connect?next=" + url.QueryEscape(fmt.Sprintf("/party/%d", party.ID))
				writeJSON(w, http.StatusBadRequest, map[string]string{
					"status":  "error",
					"message": "Conecte sua conta do Mercado Pago antes de gerar links de pagamento. Redirecionando...",
					"action":  "redirect",
					"url":     connectURL,
				})
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"status":  "error",
				"message": "O organizador dono deste evento precisa conectar uma conta do Mercado Pago antes de gerar links pagos.",
			})
			return
		}

		g, err := s.Repo.CreatePendingOwnerInviteGuestWithCapacity(r.Context(), party.ID, user.ID, guestName, "mercadopago", randomURLToken(24), party.TicketPriceCents)
		if errors.Is(err, repository.ErrCapacityExceeded) {
			writeJSON(w, http.StatusConflict, map[string]string{"status": "error", "message": "O limite de convidados deste evento foi atingido."})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "Erro ao salvar convidado."})
			return
		}
		payLink := s.Renderer.ExternalBaseURL(r) + "/buy_ticket/owner_invite/" + *g.PurchaseLinkID
		writeJSON(w, http.StatusOK, map[string]any{
			"status":       "success",
			"message":      fmt.Sprintf("Link de pagamento gerado para %s.", guestName),
			"payment_link": payLink,
		})
		return
	}

	var payEmail, payTaxID, payCell string
	if user.Email != "" {
		payEmail = user.Email
	}
	if user.TaxID != nil {
		payTaxID = *user.TaxID
	}
	if user.Cellphone != nil {
		payCell = *user.Cellphone
	}
	if payTaxID == "" || payCell == "" {
		nextURL := fmt.Sprintf("/party/%d", party.ID)
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"status":  "error",
			"message": "Seu perfil precisa ter CPF/CNPJ e Telefone para gerar links de pagamento. Redirecionando...",
			"action":  "redirect",
			"url":     "/complete_profile?next=" + url.QueryEscape(nextURL),
		})
		return
	}

	if maxGuests, used, capErr := s.Repo.GuestCapacity(r.Context(), party.ID); capErr == nil && maxGuests != nil && used >= *maxGuests {
		writeJSON(w, http.StatusConflict, map[string]string{"status": "error", "message": "O limite de convidados deste evento foi atingido."})
		return
	}

	qrHash, err := s.Repo.GenerateGuestQRHash(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "Erro ao gerar convite."})
		return
	}
	gPlaceholder := models.Guest{Name: guestName, QRHash: qrHash}
	params, b64QR, err := s.createPixForActiveProvider(r.Context(), *party, gPlaceholder, payment.PayerInput{
		Name:  guestName,
		Email: payEmail,
		TaxID: payTaxID,
	}, payCell, randomURLToken(16))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "Erro ao se comunicar com o serviço de pagamento."})
		return
	}

	qrFile, err := s.savePixQRBase64(r, b64QR, params.Provider+"_"+params.ChargeID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "Erro ao salvar QR Code."})
		return
	}
	params.QRFilename = qrFile

	g, err := s.Repo.CreatePaymentGuestWithCapacity(r.Context(), party.ID, user.ID, guestName, qrHash, "pending_owner_invite", params, nil, true)
	if errors.Is(err, repository.ErrCapacityExceeded) {
		writeJSON(w, http.StatusConflict, map[string]string{"status": "error", "message": "O limite de convidados deste evento foi atingido."})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "Erro ao salvar convidado."})
		return
	}

	payLink := s.Renderer.ExternalBaseURL(r) + "/buy_ticket/owner_invite/" + *g.PurchaseLinkID
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"message":      fmt.Sprintf("Link de pagamento gerado para %s.", guestName),
		"payment_link": payLink,
	})
}

func (s *Server) handleBuyTicketOwnerInvite(w http.ResponseWriter, r *http.Request) {
	linkID := chi.URLParam(r, "purchaseLinkID")
	guest, err := s.Repo.GetGuestByPurchaseLinkID(r.Context(), linkID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	party, err := s.Repo.GetPartyByID(r.Context(), guest.PartyID)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	if guest.PaymentStatus == "paid" {
		if ident := publicPaymentIdentifier(*guest); ident != "" {
			http.Redirect(w, r, "/show_ticket_payment/"+ident, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
			return
		}
		s.Renderer.Render(w, r, "show_ticket_payment.html", map[string]any{
			"guest":           s.guestToMap(r, *guest, *party),
			"payment_pending": false,
		})
		return
	}

	if guest.PaymentStatus == "refunded" {
		web.AddFlash(w, "danger", "Este ingresso foi estornado e não é mais válido.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/p/"+party.ShareableLinkID, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}

	if ident := publicPaymentIdentifier(*guest); ident != "" &&
		guest.PaymentChargeID != nil && *guest.PaymentChargeID != "" &&
		guest.PixQRCodeFilename != nil && *guest.PixQRCodeFilename != "" &&
		(guest.PaymentStatus == "pending" || guest.PaymentStatus == "pending_owner_invite") &&
		!isPixExpired(*guest) {
		http.Redirect(w, r, "/show_ticket_payment/"+ident, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}

	if guest.PaymentStatus == "failed" || isPixExpired(*guest) {
		if maxGuests, used, capErr := s.Repo.GuestCapacity(r.Context(), party.ID); capErr == nil && maxGuests != nil && used >= *maxGuests {
			web.AddFlash(w, "warning", "Este evento atingiu a capacidade máxima de convidados.", s.Cfg.SessionCookieSecure)
			http.Redirect(w, r, "/p/"+party.ShareableLinkID, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
			return
		}
	}

	providerName := guest.PaymentProvider
	if providerName == "" {
		providerName = s.Cfg.PaymentProvider
	}
	priceDisplay := strings.ReplaceAll(fmt.Sprintf("%.2f", party.TicketPriceFloat()), ".", ",")
	inviteBD := s.feeBreakdown(party.TicketPriceCents, providerName)
	inviteFeeDisplay := formatCentsDecimal(inviteBD.ServiceFeeCents)
	inviteTotalDisplay := formatCentsDecimal(inviteBD.TotalChargeCents)
	inviteHasFee := inviteBD.ServiceFeeCents > 0

	if providerName == "mercadopago" {
		ownerAcc, accErr := s.Repo.GetMercadoPagoAccountByUserID(r.Context(), party.UserID)
		if accErr != nil || !ownerAcc.IsActive {
			s.Renderer.Render(w, r, "buy_ticket_owner_invite.html", map[string]any{
				"guest":                  s.guestToMap(r, *guest, *party),
				"party":                  partyToMap(*party),
				"ticket_price_display":   priceDisplay,
				"service_fee_display":    inviteFeeDisplay,
				"total_with_fee_display": inviteTotalDisplay,
				"has_service_fee":        inviteHasFee,
				"mp_unavailable":         true,
				"flash_messages":         []web.FlashMessage{{Category: "warning", Message: "O organizador ainda não conectou sua conta de recebimento. Tente mais tarde."}},
			})
			return
		}

		if r.Method == http.MethodPost {
			payerEmail := strings.ToLower(strings.TrimSpace(r.FormValue("payer_email")))
			payerTaxID := strings.TrimSpace(r.FormValue("payer_tax_id"))
			if !s.verifyTurnstile(r) {
				s.Renderer.Render(w, r, "buy_ticket_owner_invite.html", map[string]any{
					"guest":                  s.guestToMap(r, *guest, *party),
					"party":                  partyToMap(*party),
					"ticket_price_display":   priceDisplay,
					"service_fee_display":    inviteFeeDisplay,
					"total_with_fee_display": inviteTotalDisplay,
					"has_service_fee":        inviteHasFee,
					"payer_email":            payerEmail,
					"payer_tax_id":           payerTaxID,
					"flash_messages":         []web.FlashMessage{{Category: "danger", Message: "Falha na verificação anti-bot. Tente novamente."}},
				})
				return
			}
			validDoc, _, docDigits := payment.ValidateCPForCNPJ(payerTaxID)

			if payerEmail == "" || !strings.Contains(payerEmail, "@") {
				s.Renderer.Render(w, r, "buy_ticket_owner_invite.html", map[string]any{
					"guest":                  s.guestToMap(r, *guest, *party),
					"party":                  partyToMap(*party),
					"ticket_price_display":   priceDisplay,
					"service_fee_display":    inviteFeeDisplay,
					"total_with_fee_display": inviteTotalDisplay,
					"has_service_fee":        inviteHasFee,
					"payer_email":            payerEmail,
					"payer_tax_id":           payerTaxID,
					"flash_messages":         []web.FlashMessage{{Category: "danger", Message: "Informe um e-mail válido para gerar o Pix."}},
				})
				return
			}
			if !validDoc {
				s.Renderer.Render(w, r, "buy_ticket_owner_invite.html", map[string]any{
					"guest":                  s.guestToMap(r, *guest, *party),
					"party":                  partyToMap(*party),
					"ticket_price_display":   priceDisplay,
					"service_fee_display":    inviteFeeDisplay,
					"total_with_fee_display": inviteTotalDisplay,
					"has_service_fee":        inviteHasFee,
					"payer_email":            payerEmail,
					"payer_tax_id":           payerTaxID,
					"flash_messages":         []web.FlashMessage{{Category: "danger", Message: "Informe um CPF ou CNPJ válido (apenas números)."}},
				})
				return
			}

			params, b64QR, err := s.createPixForActiveProvider(r.Context(), *party, *guest, payment.PayerInput{
				Name:  guest.Name,
				Email: payerEmail,
				TaxID: docDigits,
			}, "", randomURLToken(16))
			if err != nil {
				msg := "Não foi possível gerar a cobrança Pix. Tente novamente."
				var ge *payment.GatewayError
				if errors.As(err, &ge) {
					msg = ge.Msg
				}
				s.Renderer.Render(w, r, "buy_ticket_owner_invite.html", map[string]any{
					"guest":                s.guestToMap(r, *guest, *party),
					"party":                partyToMap(*party),
					"ticket_price_display": priceDisplay,
					"payer_email":          payerEmail,
					"payer_tax_id":         payerTaxID,
					"flash_messages":       []web.FlashMessage{{Category: "danger", Message: msg}},
				})
				return
			}

			qrFile, err := s.savePixQRBase64(r, b64QR, params.Provider+"_"+params.ChargeID)
			if err != nil {
				http.Error(w, "Erro ao salvar QR Code", http.StatusInternalServerError)
				return
			}
			if guest.PixQRCodeFilename != nil && *guest.PixQRCodeFilename != "" {
				_ = s.Storage.Delete(r.Context(), s.Cfg.PaymentQRCodesFolder+"/"+filepath.Base(*guest.PixQRCodeFilename))
			}
			params.QRFilename = qrFile
			if err := s.Repo.UpdateGuestPaymentChargeWithCapacity(r.Context(), party.ID, guest.ID, guest.Name, "pending_owner_invite", params); err != nil {
				if errors.Is(err, repository.ErrCapacityExceeded) {
					web.AddFlash(w, "warning", "Este evento atingiu a capacidade máxima de convidados.", s.Cfg.SessionCookieSecure)
					http.Redirect(w, r, "/p/"+party.ShareableLinkID, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
					return
				}
				http.Error(w, "Erro ao atualizar cobrança", http.StatusInternalServerError)
				return
			}
			if curUser := auth.UserFromContext(r.Context()); curUser != nil && guest.PurchasedByUserID == nil {
				_ = s.Repo.SetGuestPurchasedBy(r.Context(), guest.ID, curUser.ID)
			}
			ident := params.PaymentToken
			if guest.PaymentToken != nil && *guest.PaymentToken != "" {
				ident = *guest.PaymentToken
			}
			http.Redirect(w, r, "/show_ticket_payment/"+ident, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
			return
		}

		defaultEmail, defaultDoc := "", ""
		if curUser := auth.UserFromContext(r.Context()); curUser != nil {
			defaultEmail = curUser.Email
			if curUser.TaxID != nil {
				defaultDoc = *curUser.TaxID
			}
		}
		s.Renderer.Render(w, r, "buy_ticket_owner_invite.html", map[string]any{
			"guest":                s.guestToMap(r, *guest, *party),
			"party":                partyToMap(*party),
			"ticket_price_display": priceDisplay,
			"payer_email":          defaultEmail,
			"payer_tax_id":         defaultDoc,
		})
		return
	}

	adder, _ := s.Repo.GetUserByID(r.Context(), guest.AddedByUserID)
	payer := payment.PayerInput{Name: guest.Name, Email: "sememail@qrpass.com.br", TaxID: "00000000000"}
	cellphone := "00000000000"
	if adder != nil {
		if adder.Email != "" {
			payer.Email = adder.Email
		}
		if adder.TaxID != nil && *adder.TaxID != "" {
			payer.TaxID = *adder.TaxID
		}
		if adder.Cellphone != nil && *adder.Cellphone != "" {
			cellphone = *adder.Cellphone
		}
	}

	params, b64QR, err := s.createPixForActiveProvider(r.Context(), *party, *guest, payer, cellphone, randomURLToken(16))
	if err != nil {
		s.Renderer.Render(w, r, "show_ticket_payment.html", map[string]any{
			"guest":           s.guestToMap(r, *guest, *party),
			"payment_pending": false,
			"error_message":   "Falha ao gerar Pix.",
			"flash_messages":  []web.FlashMessage{{Category: "danger", Message: "Não foi possível gerar a cobrança PIX: " + err.Error()}},
		})
		return
	}

	qrFile, err := s.savePixQRBase64(r, b64QR, params.Provider+"_"+params.ChargeID)
	if err != nil {
		http.Error(w, "Erro ao salvar QR Code", http.StatusInternalServerError)
		return
	}
	if guest.PixQRCodeFilename != nil && *guest.PixQRCodeFilename != "" {
		_ = s.Storage.Delete(r.Context(), s.Cfg.PaymentQRCodesFolder+"/"+filepath.Base(*guest.PixQRCodeFilename))
	}
	params.QRFilename = qrFile
	if err := s.Repo.UpdateGuestPaymentChargeWithCapacity(r.Context(), party.ID, guest.ID, guest.Name, "pending_owner_invite", params); err != nil {
		if errors.Is(err, repository.ErrCapacityExceeded) {
			web.AddFlash(w, "warning", "Este evento atingiu a capacidade máxima de convidados.", s.Cfg.SessionCookieSecure)
			http.Redirect(w, r, "/p/"+party.ShareableLinkID, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
			return
		}
		http.Error(w, "Erro ao atualizar cobrança", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/show_ticket_payment/"+params.PaymentToken, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
}

const maxTicketsPerOrder = 10

func (s *Server) handleBuyTicketPublic(w http.ResponseWriter, r *http.Request) {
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

	if !party.AllowPublicPurchase {
		web.AddFlash(w, "info", "Compra de ingressos online não está disponível para este evento.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/p/"+party.ShareableLinkID, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}
	if party.SalesPausedAt(time.Now()) {
		web.AddFlash(w, "warning", "As vendas deste evento estão pausadas pelo organizador.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/p/"+party.ShareableLinkID, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}

	user := auth.UserFromContext(r.Context())
	buyURL := fmt.Sprintf("/buy_ticket/party/%d", party.ID)
	priceDisplay := strings.ReplaceAll(fmt.Sprintf("%.2f", party.TicketPriceFloat()), ".", ",")
	now := time.Now().UTC()
	tiers, _ := s.Repo.ListTicketTiersWithStatus(r.Context(), party.ID, now)

	tierMaps := make([]map[string]any, 0, len(tiers))
	for _, t := range tiers {
		if t.AvailabilityState == models.TierStateInactive {
			continue
		}
		tierMaps = append(tierMaps, map[string]any{
			"id":                 t.ID,
			"name":               t.Name,
			"description":        derefString(t.Description),
			"price_cents":        t.PriceCents,
			"price_float":        t.PriceFloat(),
			"price_display":      formatCentsDecimal(t.PriceCents),
			"availability_state": t.AvailabilityState,
			"remaining":          t.Remaining,
			"is_open":            t.AvailabilityState == models.TierStateOpen,
		})
	}
	hasTiers := len(tierMaps) > 0
	cupomCode := repository.NormalizeCouponCode(r.URL.Query().Get("cupom"))

	buyerNameDefault := ""
	buyerEmailDefault := ""
	buyerTaxIDDefault := ""
	buyerCellDefault := ""
	if user != nil {
		buyerNameDefault = user.DisplayName()
		buyerEmailDefault = user.Email
		buyerTaxIDDefault = derefString(user.TaxID)
		buyerCellDefault = derefString(user.Cellphone)
	}

	if r.Method == http.MethodGet {
		// Reuse an open Pix instead of creating a duplicate order for logged-in users.
		if user != nil {
			if err := s.Repo.ExpireStaleTicketOrders(r.Context(), party.ID, user.ID); err == nil {
				if existing, err := s.Repo.GetPendingTicketOrder(r.Context(), party.ID, user.ID); err == nil &&
					existing.PaymentChargeID != nil && *existing.PaymentChargeID != "" && !isOrderPixExpired(*existing) {
					http.Redirect(w, r, "/show_ticket_order/"+existing.PublicToken, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
					return
				}
			}
		}
		initBD := s.feeBreakdown(party.TicketPriceCents, "")
		pixFeePct := 0.0
		platFeePct := 0.0
		if s.Cfg.PaymentProvider == "mercadopago" {
			pixFeePct = s.Cfg.MercadoPagoPixFeePercent
			platFeePct = s.Cfg.MercadoPagoPlatformFeePercent
		}
		s.Renderer.Render(w, r, "buy_ticket_public.html", map[string]any{
			"party":                   partyToMap(*party),
			"ticket_price_display":    priceDisplay,
			"service_fee_display":     formatCentsDecimal(initBD.ServiceFeeCents),
			"total_with_fee_display":  formatCentsDecimal(initBD.TotalChargeCents),
			"has_service_fee":         s.Cfg.PaymentProvider == "mercadopago",
			"platform_fee_percent":    platFeePct,
			"pix_fee_percent":         pixFeePct,
			"max_quantity":            maxTicketsPerOrder,
			"guest_name_default":      buyerNameDefault,
			"tiers":                   tierMaps,
			"has_tiers":               hasTiers,
			"cupom":                   cupomCode,
			"is_logged_in":            user != nil,
			"buyer_name_default":      buyerNameDefault,
			"buyer_email_default":     buyerEmailDefault,
			"buyer_tax_id_default":    buyerTaxIDDefault,
			"buyer_cellphone_default": buyerCellDefault,
			"needs_cellphone":         s.Cfg.PaymentProvider == "abacatepay",
		})
		return
	}

	if !s.verifyTurnstile(r) {
		web.AddFlash(w, "danger", "Falha na verificação anti-bot. Tente novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, buyURL, http.StatusFound) //nolint:gosec // fixed local path
		return
	}

	buyerName := strings.TrimSpace(r.FormValue("buyer_name"))
	if buyerName == "" && user != nil {
		buyerName = user.DisplayName()
	}
	buyerEmail := strings.ToLower(strings.TrimSpace(r.FormValue("buyer_email")))
	if buyerEmail == "" && user != nil {
		buyerEmail = strings.ToLower(strings.TrimSpace(user.Email))
	}
	buyerTaxID := strings.TrimSpace(r.FormValue("buyer_tax_id"))
	if buyerTaxID == "" && user != nil {
		buyerTaxID = derefString(user.TaxID)
	}
	buyerCell := strings.TrimSpace(r.FormValue("buyer_cellphone"))
	if buyerCell == "" && user != nil {
		buyerCell = derefString(user.Cellphone)
	}

	if user == nil {
		if buyerName == "" || len(buyerName) > 120 {
			web.AddFlash(w, "danger", "Informe seu nome completo para receber os ingressos.", s.Cfg.SessionCookieSecure)
			http.Redirect(w, r, buyURL, http.StatusFound) //nolint:gosec // fixed local path
			return
		}
		if buyerEmail == "" || !strings.Contains(buyerEmail, "@") || len(buyerEmail) > 120 {
			web.AddFlash(w, "danger", "Informe um e-mail válido para enviarmos seus ingressos.", s.Cfg.SessionCookieSecure)
			http.Redirect(w, r, buyURL, http.StatusFound) //nolint:gosec // fixed local path
			return
		}
	}

	items, msg := parseMixedCartSubmission(r, tiers, buyerName)
	if msg != "" {
		web.AddFlash(w, "danger", msg, s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, buyURL, http.StatusFound) //nolint:gosec // fixed local path
		return
	}
	submittedCoupon := repository.NormalizeCouponCode(r.FormValue("coupon_code"))

	if user != nil {
		if err := s.Repo.ExpireStaleTicketOrders(r.Context(), party.ID, user.ID); err != nil {
			http.Error(w, "Erro ao verificar pedidos pendentes", http.StatusInternalServerError)
			return
		}
		if existing, err := s.Repo.GetPendingTicketOrder(r.Context(), party.ID, user.ID); err == nil {
			if existing.PaymentChargeID != nil && *existing.PaymentChargeID != "" && !isOrderPixExpired(*existing) {
				web.AddFlash(w, "info", "Você já possui uma cobrança pendente para este evento.", s.Cfg.SessionCookieSecure)
				http.Redirect(w, r, "/show_ticket_order/"+existing.PublicToken, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
				return
			}
			_ = s.Repo.MarkTicketOrderFailed(r.Context(), existing.ID)
		}
	} else {
		if err := s.Repo.ExpireStaleTicketOrdersByEmail(r.Context(), party.ID, buyerEmail); err != nil {
			http.Error(w, "Erro ao verificar pedidos pendentes", http.StatusInternalServerError)
			return
		}
		if existing, err := s.Repo.GetPendingTicketOrderByEmail(r.Context(), party.ID, buyerEmail); err == nil {
			if existing.PaymentChargeID != nil && *existing.PaymentChargeID != "" && !isOrderPixExpired(*existing) {
				if s.hasOrderManageAccess(r, *existing) {
					web.AddFlash(w, "info", "Já existe uma cobrança Pix pendente para este e-mail.", s.Cfg.SessionCookieSecure)
					http.Redirect(w, r, "/show_ticket_order/"+existing.PublicToken, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
					return
				}
				web.AddFlash(w, "warning", "Já existe uma cobrança Pix pendente para este e-mail neste evento. Utilize o link original do pedido ou aguarde a expiração do Pix.", s.Cfg.SessionCookieSecure)
				http.Redirect(w, r, fmt.Sprintf("/buy_ticket/party/%d", party.ID), http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
				return
			}
			_ = s.Repo.MarkTicketOrderFailed(r.Context(), existing.ID)
		}
	}

	addedByID := party.UserID
	var buyerUserID *int64
	if user != nil {
		addedByID = user.ID
		idCopy := user.ID
		buyerUserID = &idCopy
	}

	order, err := s.Repo.CreateCartTicketOrder(r.Context(), repository.CartOrderParams{
		PartyID:              party.ID,
		AddedByUserID:        addedByID,
		BuyerUserID:          buyerUserID,
		BuyerName:            buyerName,
		BuyerEmail:           buyerEmail,
		BuyerTaxID:           buyerTaxID,
		BuyerCellphone:       buyerCell,
		Provider:             s.Cfg.PaymentProvider,
		CouponCode:           submittedCoupon,
		Items:                items,
		LegacyUnitPriceCents: party.TicketPriceCents,
	})
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrCapacityExceeded):
			web.AddFlash(w, "danger", "O limite de convidados deste evento foi atingido.", s.Cfg.SessionCookieSecure)
		case errors.Is(err, repository.ErrTierUnavailable):
			web.AddFlash(w, "danger", "Um dos lotes selecionados não está mais disponível.", s.Cfg.SessionCookieSecure)
		case errors.Is(err, repository.ErrTierCapacityExceeded):
			web.AddFlash(w, "danger", "Não há estoque suficiente em um dos lotes selecionados.", s.Cfg.SessionCookieSecure)
		case errors.Is(err, repository.ErrCouponInvalid):
			web.AddFlash(w, "danger", "Cupom de desconto inválido ou expirado.", s.Cfg.SessionCookieSecure)
		case errors.Is(err, repository.ErrCouponUsageExceeded):
			web.AddFlash(w, "danger", "Este cupom atingiu o limite máximo de usos.", s.Cfg.SessionCookieSecure)
		case errors.Is(err, repository.ErrCouponNotApplicable):
			web.AddFlash(w, "danger", "Este cupom não se aplica aos ingressos selecionados.", s.Cfg.SessionCookieSecure)
		default:
			if user != nil {
				if existing, findErr := s.Repo.GetPendingTicketOrder(r.Context(), party.ID, user.ID); findErr == nil {
					http.Redirect(w, r, "/show_ticket_order/"+existing.PublicToken, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
					return
				}
			}
			http.Error(w, "Erro ao salvar pedido", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, buyURL, http.StatusFound) //nolint:gosec // fixed local path
		return
	}

	s.setOrderManageCookie(w, order)

	// Free events or 100% coupon orders are confirmed immediately without Pix.
	if order.TotalPriceCents == 0 {
		s.dispatchOrderEmailAsync(order.ID, s.publicBaseURL(r))
		web.AddFlash(w, "success", "Seus ingressos estão prontos!", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/show_ticket_order/"+order.PublicToken, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}

	if strings.TrimSpace(buyerTaxID) == "" {
		_ = s.Repo.MarkTicketOrderFailed(r.Context(), order.ID)
		web.AddFlash(w, "danger", "Informe um CPF ou CNPJ válido para gerar o pagamento Pix.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, buyURL, http.StatusFound) //nolint:gosec // fixed local path
		return
	}
	if s.Cfg.PaymentProvider == "mercadopago" || user == nil || user.TaxID == nil || *user.TaxID != buyerTaxID {
		if okDoc, _, _ := payment.ValidateCPForCNPJ(buyerTaxID); !okDoc {
			_ = s.Repo.MarkTicketOrderFailed(r.Context(), order.ID)
			web.AddFlash(w, "danger", "Informe um CPF ou CNPJ válido para gerar o pagamento Pix.", s.Cfg.SessionCookieSecure)
			http.Redirect(w, r, buyURL, http.StatusFound) //nolint:gosec // fixed local path
			return
		}
	}
	if s.Cfg.PaymentProvider == "abacatepay" && strings.TrimSpace(buyerCell) == "" {
		_ = s.Repo.MarkTicketOrderFailed(r.Context(), order.ID)
		web.AddFlash(w, "danger", "Informe um telefone válido para gerar o pagamento Pix.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, buyURL, http.StatusFound) //nolint:gosec // fixed local path
		return
	}

	orderParty := *party
	orderParty.TicketPriceCents = order.TotalPriceCents
	orderGuest := models.Guest{
		Name:            fmt.Sprintf("%d ingresso(s)", order.Quantity),
		QRHash:          order.PublicToken,
		PaymentProvider: s.Cfg.PaymentProvider,
		PartyID:         party.ID,
	}
	params, b64QR, err := s.createPixForActiveProvider(r.Context(), orderParty, orderGuest, payment.PayerInput{
		Name:  buyerName,
		Email: buyerEmail,
		TaxID: buyerTaxID,
	}, buyerCell, randomURLToken(16))
	if err != nil {
		_ = s.Repo.MarkTicketOrderFailed(r.Context(), order.ID)
		msg := "Erro ao gerar a cobrança Pix. Tente novamente mais tarde."
		var ge *payment.GatewayError
		if errors.As(err, &ge) {
			msg = ge.Msg
		}
		web.AddFlash(w, "danger", msg, s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, buyURL, http.StatusFound) //nolint:gosec // fixed local path
		return
	}
	qrFile, err := s.savePixQRBase64(r, b64QR, params.Provider+"_"+params.ChargeID)
	if err != nil {
		_ = s.Repo.MarkTicketOrderFailed(r.Context(), order.ID)
		http.Error(w, "Erro ao salvar QR Code", http.StatusInternalServerError)
		return
	}
	params.QRFilename = qrFile
	if err := s.Repo.UpdateTicketOrderCharge(r.Context(), order.ID, params); err != nil {
		_ = s.Repo.MarkTicketOrderFailed(r.Context(), order.ID)
		http.Error(w, "Erro ao salvar cobrança", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/show_ticket_order/"+order.PublicToken, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
}

// parseTicketNames reads quantity and guest_name_1..N from the purchase form.
func parseTicketNames(r *http.Request, fallbackName string) (int, []string, string) {
	quantity, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("quantity")))
	if quantity < 1 {
		quantity = 1
	}
	if quantity > maxTicketsPerOrder {
		quantity = maxTicketsPerOrder
	}
	names := make([]string, 0, quantity)
	for i := 1; i <= quantity; i++ {
		name := strings.TrimSpace(r.FormValue(fmt.Sprintf("guest_name_%d", i)))
		if name == "" && i == 1 {
			name = fallbackName
		}
		if name == "" {
			return quantity, nil, fmt.Sprintf("Informe o nome do convidado %d.", i)
		}
		if len(name) > 100 {
			return quantity, nil, fmt.Sprintf("O nome do convidado %d deve ter até 100 caracteres.", i)
		}
		names = append(names, name)
	}
	return quantity, names, ""
}

// orderPaymentGuest builds the synthetic guest used by the provider status and
// invariant helpers, which only need a reference and an expected amount.
func orderPaymentGuest(o models.TicketOrder) models.Guest {
	total := o.TotalPriceCents
	return models.Guest{
		Name:               fmt.Sprintf("%d ingresso(s)", o.Quantity),
		QRHash:             o.PublicToken,
		PartyID:            o.PartyID,
		PaymentStatus:      o.PaymentStatus,
		PaymentProvider:    o.PaymentProvider,
		PaymentChargeID:    o.PaymentChargeID,
		PurchasePriceCents: &total,
	}
}

func (s *Server) applyOrderStatusTransition(ctx context.Context, order models.TicketOrder, res payment.PaymentStatusResult) (string, error) {
	switch res.Status {
	case "PAID":
		changed, err := s.Repo.MarkTicketOrderPaid(ctx, order.ID)
		if err != nil {
			return "", err
		}
		if order.PixQRCodeFilename != nil && *order.PixQRCodeFilename != "" {
			_ = s.Storage.Delete(ctx, s.Cfg.PaymentQRCodesFolder+"/"+filepath.Base(*order.PixQRCodeFilename))
		}
		if changed {
			s.dispatchOrderEmailAsync(order.ID, s.publicBaseURL(nil))
			return "PAID_NEW", nil
		}
		return "PAID_EXISTING", nil
	case "REFUNDED":
		if err := s.Repo.MarkTicketOrderRefunded(ctx, order.ID); err != nil {
			return "", err
		}
		return "REFUNDED", nil
	case "EXPIRED", "FAILED":
		if order.PaymentStatus == "pending" {
			_ = s.Repo.MarkTicketOrderExpired(ctx, order.ID)
		}
		return "EXPIRED", nil
	default:
		return res.Status, nil
	}
}

func (s *Server) orderViewData(r *http.Request, order models.TicketOrder, party models.Party, guests []models.Guest) map[string]any {
	if guests == nil {
		guests, _ = s.Repo.ListGuestsByOrderID(r.Context(), order.ID)
	}
	pixURL := ""
	if order.PixQRCodeFilename != nil && *order.PixQRCodeFilename != "" {
		key := s.Cfg.PaymentQRCodesFolder + "/" + filepath.Base(*order.PixQRCodeFilename)
		if data, _, err := s.Storage.Get(r.Context(), key); err == nil {
			pixURL = "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)
		} else if pre, err := s.Storage.PresignedURL(r.Context(), key, time.Hour); err == nil {
			pixURL = pre
		}
	}
	emv := derefString(order.PixEMVCode)
	ticketURL := derefString(order.PaymentTicketURL)
	expiresISO := ""
	if order.PixExpiresAt != nil {
		expiresISO = order.PixExpiresAt.In(s.BRLoc).Format(time.RFC3339)
	}
	guestMaps := make([]map[string]any, 0, len(guests))
	for _, g := range guests {
		guestMaps = append(guestMaps, s.guestToMap(r, g, party))
	}
	canEditNames := s.hasOrderManageAccess(r, order) &&
		(order.PaymentStatus == "paid" || order.PaymentStatus == "pending")
	items, _ := s.Repo.ListTicketOrderItems(r.Context(), order.ID)
	itemMaps := make([]map[string]any, 0, len(items))
	for _, it := range items {
		itemMaps = append(itemMaps, map[string]any{
			"tier_name":     it.TierNameSnapshot,
			"quantity":      it.Quantity,
			"total_display": formatCentsDecimal(it.UnitPriceCents * int64(it.Quantity)),
		})
	}
	bd := s.feeBreakdown(order.TotalPriceCents, order.PaymentProvider)
	return map[string]any{
		"party": partyToMap(party),
		"order": map[string]any{
			"id":                   order.ID,
			"public_token":         order.PublicToken,
			"quantity":             order.Quantity,
			"unit_price":           float64(order.UnitPriceCents) / 100.0,
			"subtotal_display":     formatCentsDecimal(order.SubtotalCents),
			"discount_display":     formatCentsDecimal(order.DiscountCents),
			"has_discount":         order.DiscountCents > 0,
			"coupon_code":          derefString(order.CouponCodeSnapshot),
			"total_price":          order.TotalPriceFloat(),
			"total_price_display":  strings.ReplaceAll(fmt.Sprintf("%.2f", order.TotalPriceFloat()), ".", ","),
			"net_price_display":    formatCentsDecimal(bd.NetCents),
			"service_fee_display":  formatCentsDecimal(bd.ServiceFeeCents),
			"total_charge_display": formatCentsDecimal(bd.TotalChargeCents),
			"has_service_fee":      bd.ServiceFeeCents > 0,
			"payment_status":       order.PaymentStatus,
			"pix_qr_code_url":      pixURL,
			"pix_emv_code":         emv,
			"payment_ticket_url":   ticketURL,
			"pix_expires_iso":      expiresISO,
			"buyer_email":          derefString(order.BuyerEmail),
			"email_sent":           order.EmailSentAt != nil,
		},
		"order_items":     itemMaps,
		"email_enabled":   s.Mailer != nil && s.Mailer.Enabled(),
		"guests":          guestMaps,
		"payment_pending": order.PaymentStatus == "pending",
		"is_expired":      order.PaymentStatus == "expired" || order.PaymentStatus == "failed",
		"can_edit_names":  canEditNames,
	}
}

func (s *Server) handleShowTicketOrder(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "orderToken")
	order, err := s.Repo.GetTicketOrderByPublicToken(r.Context(), token)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	party, err := s.Repo.GetPartyByID(r.Context(), order.PartyID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	guests, _ := s.Repo.ListGuestsByOrderID(r.Context(), order.ID)
	s.Renderer.Render(w, r, "show_ticket_order.html", s.orderViewData(r, *order, *party, guests))
}

func (s *Server) handleRenameOrderGuest(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "orderToken")
	order, err := s.Repo.GetTicketOrderByPublicToken(r.Context(), token)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if !s.hasOrderManageAccess(r, *order) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	party, err := s.Repo.GetPartyByID(r.Context(), order.PartyID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if party.EventDate != nil {
		today := time.Now().In(s.BRLoc).Format("2006-01-02")
		eventDay := party.EventDate.Format("2006-01-02")
		if eventDay < today {
			web.AddFlash(w, "danger", "O evento já aconteceu; os nomes não podem mais ser alterados.", s.Cfg.SessionCookieSecure)
			http.Redirect(w, r, "/show_ticket_order/"+order.PublicToken, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
			return
		}
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" || len(name) > 100 {
		web.AddFlash(w, "danger", "Informe um nome válido (até 100 caracteres).", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/show_ticket_order/"+order.PublicToken, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}
	if err := s.Repo.UpdateOrderGuestName(r.Context(), order.ID, chi.URLParam(r, "qrHash"), name); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Erro ao atualizar o nome.", http.StatusInternalServerError)
		return
	}
	web.AddFlash(w, "success", "Nome do ingresso atualizado.", s.Cfg.SessionCookieSecure)
	http.Redirect(w, r, "/show_ticket_order/"+order.PublicToken, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
}

func (s *Server) handleCheckOrderStatus(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "orderToken")
	order, err := s.Repo.GetTicketOrderByPublicToken(r.Context(), token)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"status": "error", "message": "Pedido não encontrado."})
		return
	}
	tickets := func() []map[string]string {
		guests, _ := s.Repo.ListGuestsByOrderID(r.Context(), order.ID)
		out := make([]map[string]string, 0, len(guests))
		for _, g := range guests {
			out = append(out, map[string]string{
				"name":         g.Name,
				"qr_image_url": fmt.Sprintf("/party/qr/%s.png", g.QRHash),
			})
		}
		return out
	}
	if order.PaymentStatus == "paid" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "PAID", "type": "ticket_order", "tickets": tickets()})
		return
	}
	if order.PaymentStatus == "refunded" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "REFUNDED"})
		return
	}
	if order.PaymentStatus == "expired" || order.PaymentStatus == "failed" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "EXPIRED"})
		return
	}

	party, err := s.Repo.GetPartyByID(r.Context(), order.PartyID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error"})
		return
	}
	statusRes, err := s.checkProviderStatus(r.Context(), *party, orderPaymentGuest(*order))
	if err != nil {
		slog.Error("order status check failed", "order_id", order.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "Erro ao consultar status do pagamento."})
		return
	}
	if statusRes.Status == "PENDING" && isOrderPixExpired(*order) {
		_ = s.Repo.MarkTicketOrderExpired(r.Context(), order.ID)
		writeJSON(w, http.StatusOK, map[string]string{"status": "EXPIRED"})
		return
	}
	if order.PaymentProvider == "abacatepay" && statusRes.Status == "PAID" {
		if statusRes.AmountCents == nil || *statusRes.AmountCents < order.TotalPriceCents {
			writeJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "message": "Valor pago divergente do pedido."})
			return
		}
	}
	outcome, err := s.applyOrderStatusTransition(r.Context(), *order, statusRes)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error"})
		return
	}
	switch outcome {
	case "PAID_NEW":
		writeJSON(w, http.StatusOK, map[string]any{"status": "PAID", "type": "ticket_order", "tickets": tickets()})
	case "PAID_EXISTING":
		writeJSON(w, http.StatusOK, map[string]any{"status": "PAID", "type": "ticket_order", "tickets": tickets()})
	case "EXPIRED":
		writeJSON(w, http.StatusOK, map[string]string{"status": "EXPIRED"})
	case "REFUNDED":
		writeJSON(w, http.StatusOK, map[string]string{"status": "REFUNDED"})
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": statusRes.Status})
	}
}

func (s *Server) processOrderWebhook(w http.ResponseWriter, r *http.Request, order models.TicketOrder) {
	party, err := s.Repo.GetPartyByID(r.Context(), order.PartyID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error"})
		return
	}
	statusRes, err := s.checkProviderStatus(r.Context(), *party, orderPaymentGuest(order))
	if err != nil {
		slog.Error("order webhook verification failed", "order_id", order.ID, "err", err)
		var ge *payment.GatewayError
		if errors.As(err, &ge) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "message": "Verification failed"})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"status": "error", "message": "Provider verification error"})
		return
	}
	if order.PaymentProvider == "abacatepay" && statusRes.Status == "PAID" {
		if statusRes.AmountCents == nil || *statusRes.AmountCents < order.TotalPriceCents {
			writeJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "message": "Amount mismatch"})
			return
		}
	}
	if _, err := s.applyOrderStatusTransition(r.Context(), order, statusRes); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "success", "payment_status": statusRes.Status})
}

func (s *Server) handleShowTicketPayment(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "paymentToken")
	guest, err := s.Repo.GetGuestByPaymentToken(r.Context(), token)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	party, err := s.Repo.GetPartyByID(r.Context(), guest.PartyID)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	var pixISO string
	if guest.PixCreatedAt != nil {
		pixISO = guest.PixCreatedAt.In(s.BRLoc).Format(time.RFC3339)
	}
	var pixExpiresISO string
	if guest.PixExpiresAt != nil {
		pixExpiresISO = guest.PixExpiresAt.In(s.BRLoc).Format(time.RFC3339)
	}

	if guest.PaymentStatus == "paid" {
		if curUser := auth.UserFromContext(r.Context()); curUser != nil && guest.PurchasedByUserID == nil && guest.PurchaseLinkID != nil && *guest.PurchaseLinkID != "" {
			_ = s.Repo.SetGuestPurchasedBy(r.Context(), guest.ID, curUser.ID)
		}
		s.Renderer.Render(w, r, "show_ticket_payment.html", map[string]any{
			"guest":            s.guestToMap(r, *guest, *party),
			"payment_pending":  false,
			"pix_creation_iso": pixISO,
			"pix_expires_iso":  pixExpiresISO,
			"flash_messages":   []web.FlashMessage{{Category: "success", Message: fmt.Sprintf("Seu ingresso para %s já foi pago!", party.Name)}},
		})
		return
	}
	if (guest.PaymentStatus == "pending" || guest.PaymentStatus == "pending_owner_invite") && !isPixExpired(*guest) {
		s.Renderer.Render(w, r, "show_ticket_payment.html", map[string]any{
			"guest":            s.guestToMap(r, *guest, *party),
			"payment_pending":  true,
			"pix_creation_iso": pixISO,
			"pix_expires_iso":  pixExpiresISO,
		})
		return
	}

	if guest.PaymentStatus == "pending" || guest.PaymentStatus == "pending_owner_invite" {
		_ = s.Repo.MarkGuestPaymentFailed(r.Context(), guest.ID)
	}

	web.AddFlash(w, "warning", "Sua cobrança expirou ou falhou. Por favor, gere uma nova.", s.Cfg.SessionCookieSecure)
	if guest.PurchaseLinkID != nil && *guest.PurchaseLinkID != "" {
		http.Redirect(w, r, "/buy_ticket/owner_invite/"+*guest.PurchaseLinkID, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}
	if guest.PurchasedByUserID != nil {
		http.Redirect(w, r, fmt.Sprintf("/buy_ticket/party/%d", guest.PartyID), http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
		return
	}
	http.Redirect(w, r, "/p/"+party.ShareableLinkID, http.StatusFound) //nolint:gosec // fixed or sanitized redirect target
}

func (s *Server) handleCheckPaymentStatus(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "paymentToken")
	guest, err := s.Repo.GetGuestByPaymentToken(r.Context(), token)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"status": "error", "message": "Cobrança não encontrada."})
		return
	}
	party, err := s.Repo.GetPartyByID(r.Context(), guest.PartyID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "Erro interno."})
		return
	}

	if guest.PaymentStatus == "paid" {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":       "PAID",
			"type":         "ticket_purchase",
			"guest_name":   guest.Name,
			"qr_image_url": fmt.Sprintf("/party/qr/%s.png", guest.QRHash),
		})
		return
	}

	if guest.PaymentStatus == "pending" && isPixExpired(*guest) {
		_ = s.Repo.MarkGuestPaymentFailed(r.Context(), guest.ID)
		writeJSON(w, http.StatusOK, map[string]any{"status": "EXPIRED"})
		return
	}

	statusRes, err := s.checkProviderStatus(r.Context(), *party, *guest)
	if err != nil {
		slog.Error("payment status check failed",
			"guest_id", guest.ID,
			"charge_id", derefString(guest.PaymentChargeID),
			"err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "Erro ao consultar status do pagamento."})
		return
	}

	outcome, err := s.applyStatusTransition(r.Context(), *guest, *party, statusRes)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error"})
		return
	}

	switch outcome {
	case "PAID_NEW":
		writeJSON(w, http.StatusOK, map[string]any{
			"status":       "PAID",
			"type":         "ticket_purchase",
			"guest_name":   guest.Name,
			"qr_image_url": fmt.Sprintf("/party/qr/%s.png", guest.QRHash),
		})
	case "PAID_EXISTING":
		writeJSON(w, http.StatusOK, map[string]string{"status": "PAID", "message": "Pagamento já processado."})
	case "EXPIRED":
		writeJSON(w, http.StatusOK, map[string]string{"status": "EXPIRED"})
	case "REFUNDED":
		writeJSON(w, http.StatusOK, map[string]string{"status": "REFUNDED"})
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": statusRes.Status})
	}
}

// resolveMPConnectUserID returns the Mercado Pago account id from the signed
// data.id. The webhook body is not covered by x-signature, so a body user_id is
// only accepted when it matches the signed data.id.
func resolveMPConnectUserID(dataID string, payload map[string]any) (string, bool) {
	mpUserID := strings.TrimSpace(dataID)
	bodyUserID := strings.TrimSpace(payment.AnyToString(payload["user_id"]))
	if bodyUserID != "" && mpUserID != "" && bodyUserID != mpUserID {
		return "", false
	}
	if mpUserID == "" {
		return "", false
	}
	return mpUserID, true
}

func (s *Server) handleMercadoPagoWebhook(w http.ResponseWriter, r *http.Request) {
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 1024*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "message": "Invalid body"})
		return
	}

	var payload map[string]any
	if len(rawBody) > 0 {
		_ = json.Unmarshal(rawBody, &payload)
	}
	if payload == nil {
		payload = map[string]any{}
	}

	dataID := r.URL.Query().Get("data.id")
	if dataID == "" {
		dataID = r.URL.Query().Get("id")
	}
	if dataID == "" {
		if dataObj, ok := payload["data"].(map[string]any); ok {
			dataID = payment.AnyToString(dataObj["id"])
		}
	}

	if !payment.VerifyMercadoPagoWebhookSignature(
		r.Header.Get("x-signature"),
		r.Header.Get("x-request-id"),
		dataID,
		s.Cfg.MercadoPagoWebhookSecret,
		s.Cfg.MercadoPagoWebhookToleranceSeconds,
	) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"status": "error", "message": "Unauthorized"})
		return
	}

	topic := strings.ToLower(payment.AnyToString(payload["type"]))
	if topic == "" {
		topic = strings.ToLower(r.URL.Query().Get("type"))
	}
	if topic == "" {
		topic = strings.ToLower(r.URL.Query().Get("topic"))
	}
	action := strings.ToLower(payment.AnyToString(payload["action"]))

	if topic == "mp-connect" {
		// A assinatura x-signature cobre apenas data.id/x-request-id/ts. O corpo
		// do webhook não é assinado, então `user_id` do body não pode autorizar a
		// desativação de uma conta (replay com corpo adulterado). Usamos somente
		// o data.id assinado e rejeitamos divergência com o user_id do corpo.
		mpUserID, ok := resolveMPConnectUserID(dataID, payload)
		if !ok {
			slog.Warn("mp-connect ignorado: data.id assinado ausente ou divergente do corpo")
			writeJSON(w, http.StatusOK, map[string]string{"status": "received"})
			return
		}
		if strings.Contains(action, "deauthorized") || strings.Contains(action, "unlink") ||
			strings.Contains(action, "revoked") || action == "deleted" {
			_ = s.Repo.DeactivateMercadoPagoAccountByMPUserID(r.Context(), mpUserID)
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "received"})
		return
	}

	if topic != "payment" || dataID == "" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "received", "message": "Event ignored"})
		return
	}

	if order, err := s.Repo.GetTicketOrderByChargeIDAndProvider(r.Context(), dataID, "mercadopago"); err == nil {
		s.processOrderWebhook(w, r, *order)
		return
	}

	guest, err := s.Repo.GetGuestByChargeIDAndProvider(r.Context(), dataID, "mercadopago")
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]string{"status": "received", "message": "Unknown payment"})
		return
	}
	party, err := s.Repo.GetPartyByID(r.Context(), guest.PartyID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error"})
		return
	}

	statusRes, err := s.checkProviderStatus(r.Context(), *party, *guest)
	if err != nil {
		slog.Error("mercado pago webhook verification failed",
			"guest_id", guest.ID,
			"charge_id", derefString(guest.PaymentChargeID),
			"err", err)
		var ge *payment.GatewayError
		if errors.As(err, &ge) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "message": "Verification failed"})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"status": "error", "message": "Provider verification error"})
		return
	}

	if _, err := s.applyStatusTransition(r.Context(), *guest, *party, statusRes); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "success", "payment_status": statusRes.Status})
}

func (s *Server) handleAbacatepayWebhook(w http.ResponseWriter, r *http.Request) {
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 1024*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "message": "Invalid body"})
		return
	}

	if !payment.VerifyWebhookAuth(r, rawBody, s.Cfg.AbacateWebhookSecret) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"status": "error", "message": "Unauthorized"})
		return
	}

	var payload struct {
		Event string         `json:"event"`
		Data  map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &payload); err != nil || payload.Data == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "message": "Invalid payload"})
		return
	}

	var txID string
	var paidAmountCents int64
	hasPaidAmount := false

	switch payload.Event {
	case "transparent.completed":
		if tr, ok := payload.Data["transparent"].(map[string]any); ok {
			txID, _ = tr["id"].(string)
			if v, ok := tr["paidAmount"].(float64); ok {
				paidAmountCents = int64(v)
				hasPaidAmount = true
			} else if v, ok := tr["amount"].(float64); ok {
				paidAmountCents = int64(v)
				hasPaidAmount = true
			}
		}
	case "pix_qr_code.paid":
		txID, _ = payload.Data["id"].(string)
		if v, ok := payload.Data["amount"].(float64); ok {
			paidAmountCents = int64(v)
			hasPaidAmount = true
		}
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "received", "message": "Event not processed"})
		return
	}

	if txID == "" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "received", "message": "Event not processed"})
		return
	}

	if order, err := s.Repo.GetTicketOrderByChargeIDAndProvider(r.Context(), txID, "abacatepay"); err == nil {
		s.processOrderWebhook(w, r, *order)
		return
	}

	guest, err := s.Repo.GetGuestByChargeIDAndProvider(r.Context(), txID, "abacatepay")
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]string{"status": "received", "message": "Unknown charge"})
		return
	}
	party, err := s.Repo.GetPartyByID(r.Context(), guest.PartyID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error"})
		return
	}

	// Confirma o estado diretamente na API do provedor
	providerStatus, err := s.Abacate.CheckStatus(r.Context(), txID)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"status": "error", "message": "Provider verification failed"})
		return
	}
	if providerStatus.Status != "PAID" && providerStatus.Status != "APPROVED" {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "received", "message": "Payment not confirmed"})
		return
	}

	expectedCents := party.TicketPriceCents
	if guest.PurchasePriceCents != nil {
		expectedCents = *guest.PurchasePriceCents
	}
	// O valor do corpo do webhook só é confiável quando a autenticação por HMAC
	// cobre o body. Preferimos sempre o valor devolvido pela API do provedor e,
	// quando ele não vier, usamos o valor do corpo. Sem valor conhecido, um
	// ingresso pago nunca é liberado (fail-closed).
	authoritativeCents := providerStatus.Amount
	if authoritativeCents == nil && hasPaidAmount {
		authoritativeCents = &paidAmountCents
	}
	if expectedCents > 0 && (authoritativeCents == nil || *authoritativeCents < expectedCents) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "message": "Amount mismatch"})
		return
	}

	changed, err := s.Repo.MarkGuestPaid(r.Context(), guest.ID, party.TicketPriceCents)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error"})
		return
	}
	if guest.PixQRCodeFilename != nil && *guest.PixQRCodeFilename != "" {
		_ = s.Storage.Delete(r.Context(), s.Cfg.PaymentQRCodesFolder+"/"+filepath.Base(*guest.PixQRCodeFilename))
	}
	if changed {
		writeJSON(w, http.StatusOK, map[string]string{"status": "success", "message": "Guest ticket status updated"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "success", "message": "Ticket already paid"})
}
