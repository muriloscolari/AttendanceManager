package payment

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/muriloscolari/attendancemanager/api/internal/config"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
)

const (
	mpDefaultAuthURL       = "https://auth.mercadopago.com.br/authorization"
	mpDefaultOAuthTokenURL = "https://api.mercadopago.com/oauth/token" //nolint:gosec // public API endpoint, not a credential
	mpDefaultUsersMeURL    = "https://api.mercadopago.com/users/me"
	mpDefaultPaymentsURL   = "https://api.mercadopago.com/v1/payments"
)

var (
	ErrAccountNotLinked = errors.New("conta Mercado Pago do organizador não vinculada ou inativa")
	ErrSelfPayment      = errors.New("auto-pagamento não permitido")
	ErrInvalidPayer     = errors.New("dados do pagador inválidos")
	ErrTokenRefresh     = errors.New("falha ao renovar token OAuth do Mercado Pago")
	ErrPaymentMismatch  = errors.New("pagamento não corresponde ao ingresso")
)

// GatewayError wraps a user-facing Mercado Pago error with category errors.
type GatewayError struct {
	Kind error
	Msg  string
}

func (e *GatewayError) Error() string { return e.Msg }
func (e *GatewayError) Unwrap() error { return e.Kind }

type PixChargeResult struct {
	Provider       string
	ChargeID       string
	QRCodeBase64   string
	EMVCode        string
	ExpiresAt      *time.Time
	TicketURL      *string
	IdempotencyKey *string
}

type PaymentStatusResult struct {
	Status      string // PAID, PENDING, EXPIRED, FAILED, REFUNDED
	RawStatus   string
	AmountCents *int64
}

type OAuthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	UserID       any    `json:"user_id"`
	PublicKey    string `json:"public_key"`
	Scope        string `json:"scope"`
	LiveMode     *bool  `json:"live_mode"`
	ExpiresIn    int64  `json:"expires_in"`
}

type SellerProfile struct {
	ID       any    `json:"id"`
	Email    string `json:"email"`
	Nickname string `json:"nickname"`
}

// MercadoPagoClient implements OAuth 2.0 + PKCE and Pix Transparent Checkout.
type MercadoPagoClient struct {
	cfg           config.Config
	authURL       string
	oauthTokenURL string
	usersMeURL    string
	paymentsURL   string
	httpClient    *http.Client
}

func NewMercadoPagoClient(cfg config.Config) *MercadoPagoClient {
	return &MercadoPagoClient{
		cfg:           cfg,
		authURL:       mpDefaultAuthURL,
		oauthTokenURL: mpDefaultOAuthTokenURL,
		usersMeURL:    mpDefaultUsersMeURL,
		paymentsURL:   mpDefaultPaymentsURL,
		httpClient:    &http.Client{Timeout: 15 * time.Second},
	}
}

// SetEndpointsForTest overrides API URLs for unit testing.
func (c *MercadoPagoClient) SetEndpointsForTest(oauthTokenURL, usersMeURL, paymentsURL string) {
	if oauthTokenURL != "" {
		c.oauthTokenURL = oauthTokenURL
	}
	if usersMeURL != "" {
		c.usersMeURL = usersMeURL
	}
	if paymentsURL != "" {
		c.paymentsURL = paymentsURL
	}
}

func (c *MercadoPagoClient) IsOAuthConfigured() bool {
	return c.cfg.MercadoPagoClientID != "" &&
		c.cfg.MercadoPagoClientSecret != "" &&
		c.cfg.MercadoPagoRedirectURI != "" &&
		c.cfg.TokenEncryptionKey != ""
}

func GeneratePKCEPair() (verifier string, challenge string, err error) {
	buf := make([]byte, 48)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	verifier = base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

func (c *MercadoPagoClient) BuildAuthorizationURL(state, codeChallenge string) (string, error) {
	if c.cfg.MercadoPagoClientID == "" || c.cfg.MercadoPagoRedirectURI == "" {
		return "", errors.New("MERCADOPAGO_CLIENT_ID ou MERCADOPAGO_REDIRECT_URI não configurado")
	}
	q := url.Values{}
	q.Set("client_id", c.cfg.MercadoPagoClientID)
	q.Set("response_type", "code")
	q.Set("platform_id", "mp")
	q.Set("state", state)
	q.Set("redirect_uri", c.cfg.MercadoPagoRedirectURI)
	if c.cfg.MercadoPagoPKCEEnabled && codeChallenge != "" {
		q.Set("code_challenge", codeChallenge)
		q.Set("code_challenge_method", "S256")
	}
	return c.authURL + "?" + q.Encode(), nil
}

func (c *MercadoPagoClient) ExchangeCodeForTokens(ctx context.Context, code, codeVerifier string) (OAuthTokenResponse, error) {
	if c.cfg.MercadoPagoClientID == "" || c.cfg.MercadoPagoClientSecret == "" || c.cfg.MercadoPagoRedirectURI == "" {
		return OAuthTokenResponse{}, errors.New("credenciais OAuth do Mercado Pago incompletas")
	}
	payload := map[string]any{
		"client_id":     c.cfg.MercadoPagoClientID,
		"client_secret": c.cfg.MercadoPagoClientSecret,
		"grant_type":    "authorization_code",
		"code":          code,
		"redirect_uri":  c.cfg.MercadoPagoRedirectURI,
	}
	if c.cfg.MercadoPagoPKCEEnabled && codeVerifier != "" {
		payload["code_verifier"] = codeVerifier
	}
	if c.cfg.MercadoPagoTestMode {
		payload["test_token"] = "true"
	}
	var out OAuthTokenResponse
	if err := c.doJSON(ctx, http.MethodPost, c.oauthTokenURL, "", "", payload, &out); err != nil {
		return OAuthTokenResponse{}, fmt.Errorf("falha ao autorizar conta do Mercado Pago: %w", err)
	}
	if out.AccessToken == "" || out.RefreshToken == "" || out.UserID == nil {
		return OAuthTokenResponse{}, errors.New("resposta OAuth do Mercado Pago incompleta")
	}
	return out, nil
}

func (c *MercadoPagoClient) RefreshToken(ctx context.Context, refreshToken string) (OAuthTokenResponse, int, error) {
	if c.cfg.MercadoPagoClientID == "" || c.cfg.MercadoPagoClientSecret == "" {
		return OAuthTokenResponse{}, 0, &GatewayError{Kind: ErrTokenRefresh, Msg: "Credenciais OAuth da plataforma não configuradas."}
	}
	payload := map[string]any{
		"client_id":     c.cfg.MercadoPagoClientID,
		"client_secret": c.cfg.MercadoPagoClientSecret,
		"grant_type":    "refresh_token",
		"refresh_token": refreshToken,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return OAuthTokenResponse{}, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.oauthTokenURL, bytes.NewReader(raw))
	if err != nil {
		return OAuthTokenResponse{}, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return OAuthTokenResponse{}, 0, &GatewayError{Kind: ErrTokenRefresh, Msg: err.Error()}
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized {
		return OAuthTokenResponse{}, resp.StatusCode, &GatewayError{Kind: ErrAccountNotLinked, Msg: "Autorização do Mercado Pago expirada ou revogada pelo vendedor."}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return OAuthTokenResponse{}, resp.StatusCode, &GatewayError{Kind: ErrTokenRefresh, Msg: fmt.Sprintf("Erro ao renovar token Mercado Pago (HTTP %d)", resp.StatusCode)}
	}
	var out OAuthTokenResponse
	if err := json.Unmarshal(body, &out); err != nil || out.AccessToken == "" {
		return OAuthTokenResponse{}, resp.StatusCode, &GatewayError{Kind: ErrTokenRefresh, Msg: "Resposta de refresh do Mercado Pago sem access_token."}
	}
	return out, resp.StatusCode, nil
}

func (c *MercadoPagoClient) FetchSellerProfile(ctx context.Context, accessToken string) SellerProfile {
	var prof SellerProfile
	_ = c.doJSON(ctx, http.MethodGet, c.usersMeURL, accessToken, "", nil, &prof)
	return prof
}

type PayerInput struct {
	Name  string
	Email string
	TaxID string
}

func (c *MercadoPagoClient) CreatePixCharge(
	ctx context.Context,
	account *models.MercadoPagoAccount,
	accessToken string,
	party models.Party,
	guest models.Guest,
	payer PayerInput,
	idempotencyKey string,
) (PixChargeResult, int, error) {
	if account == nil || !account.IsActive {
		return PixChargeResult{}, 0, &GatewayError{Kind: ErrAccountNotLinked, Msg: "O organizador desta festa ainda não conectou sua conta do Mercado Pago para receber pagamentos."}
	}
	email := strings.ToLower(strings.TrimSpace(payer.Email))
	if email == "" || !strings.Contains(email, "@") {
		return PixChargeResult{}, 0, &GatewayError{Kind: ErrInvalidPayer, Msg: "Informe um e-mail válido para gerar o Pix."}
	}
	if account.MPEmail != nil && strings.EqualFold(email, strings.TrimSpace(*account.MPEmail)) {
		return PixChargeResult{}, 0, &GatewayError{Kind: ErrSelfPayment, Msg: "Não é possível gerar um Pix usando o mesmo e-mail da conta Mercado Pago do organizador."}
	}
	okDoc, docType, docDigits := ValidateCPForCNPJ(payer.TaxID)
	if !okDoc {
		return PixChargeResult{}, 0, &GatewayError{Kind: ErrInvalidPayer, Msg: "Informe um CPF ou CNPJ válido para gerar o Pix."}
	}
	if party.TicketPriceCents <= 0 {
		return PixChargeResult{}, 0, errors.New("o valor do ingresso deve ser maior que zero")
	}

	expMinutes := c.cfg.MercadoPagoPixExpirationMinutes
	if expMinutes < 30 {
		expMinutes = 60
	}
	expiresAt := time.Now().UTC().Add(time.Duration(expMinutes) * time.Minute)
	firstName, lastName := SplitFullName(fallbackStr(payer.Name, guest.Name))
	desc := fmt.Sprintf("Ingresso %s - %s", party.Name, guest.Name)
	if len(desc) > 250 {
		desc = desc[:250]
	}

	bd := CalculateMercadoPagoBreakdown(party.TicketPriceCents, c.cfg.MercadoPagoPlatformFeePercent, c.cfg.MercadoPagoPixFeePercent)
	amountFloat := float64(bd.TotalChargeCents) / 100.0
	payload := map[string]any{
		"transaction_amount": amountFloat,
		"description":        desc,
		"payment_method_id":  "pix",
		"date_of_expiration": formatMPExpiration(expiresAt),
		"external_reference": guest.QRHash,
		"payer": map[string]any{
			"email":      email,
			"first_name": firstName,
			"last_name":  lastName,
			"identification": map[string]any{
				"type":   docType,
				"number": docDigits,
			},
		},
	}
	if bd.PlatformFeeCents > 0 {
		payload["application_fee"] = float64(bd.PlatformFeeCents) / 100.0
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return PixChargeResult{}, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.paymentsURL, bytes.NewReader(raw))
	if err != nil {
		return PixChargeResult{}, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Idempotency-Key", idempotencyKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return PixChargeResult{}, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return PixChargeResult{}, resp.StatusCode, mapMPPaymentError(resp.StatusCode, string(body))
	}

	var parsed struct {
		ID                 any `json:"id"`
		PointOfInteraction struct {
			TransactionData struct {
				QRCode       string `json:"qr_code"`
				QRCodeBase64 string `json:"qr_code_base64"`
				TicketURL    string `json:"ticket_url"`
			} `json:"transaction_data"`
		} `json:"point_of_interaction"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return PixChargeResult{}, resp.StatusCode, err
	}
	chargeID := AnyToString(parsed.ID)
	tx := parsed.PointOfInteraction.TransactionData
	if chargeID == "" || tx.QRCode == "" || tx.QRCodeBase64 == "" {
		return PixChargeResult{}, resp.StatusCode, errors.New("resposta do Mercado Pago incompleta (sem dados de QR Code Pix)")
	}
	var ticketURL *string
	if isValidMPTicketURL(tx.TicketURL) {
		u := strings.TrimSpace(tx.TicketURL)
		ticketURL = &u
	}
	idem := idempotencyKey
	return PixChargeResult{
		Provider:       "mercadopago",
		ChargeID:       chargeID,
		QRCodeBase64:   tx.QRCodeBase64,
		EMVCode:        tx.QRCode,
		ExpiresAt:      &expiresAt,
		TicketURL:      ticketURL,
		IdempotencyKey: &idem,
	}, resp.StatusCode, nil
}

func (c *MercadoPagoClient) FetchPayment(ctx context.Context, accessToken, paymentID string) (map[string]any, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.paymentsURL+"/"+url.PathEscape(paymentID), nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp.StatusCode, fmt.Errorf("falha ao consultar pagamento no Mercado Pago (HTTP %d)", resp.StatusCode)
	}
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, resp.StatusCode, err
	}
	return data, resp.StatusCode, nil
}

func (c *MercadoPagoClient) ValidatePaymentInvariants(
	account *models.MercadoPagoAccount,
	party models.Party,
	guest models.Guest,
	paymentData map[string]any,
) (PaymentStatusResult, error) {
	rawStatus := strings.ToLower(AnyToString(paymentData["status"]))
	var amountCents *int64
	if v, ok := paymentData["transaction_amount"].(float64); ok {
		cVal := int64(math.Round(v * 100))
		amountCents = &cVal
	}

	if rawStatus == "approved" {
		if account == nil || !account.IsActive {
			return PaymentStatusResult{}, &GatewayError{Kind: ErrAccountNotLinked, Msg: "Conta Mercado Pago do organizador inativa."}
		}
		expectedCents := party.TicketPriceCents
		if guest.PurchasePriceCents != nil {
			expectedCents = *guest.PurchasePriceCents
		}
		expectedLiveMode := !c.cfg.MercadoPagoTestMode

		if AnyToString(paymentData["payment_method_id"]) != "pix" {
			return PaymentStatusResult{}, &GatewayError{Kind: ErrPaymentMismatch, Msg: "método de pagamento divergente do esperado (Pix)"}
		}
		if AnyToString(paymentData["currency_id"]) != "BRL" {
			return PaymentStatusResult{}, &GatewayError{Kind: ErrPaymentMismatch, Msg: "moeda divergente da esperada (BRL)"}
		}
		if expectedCents > 0 && (amountCents == nil || *amountCents < expectedCents) {
			return PaymentStatusResult{}, &GatewayError{Kind: ErrPaymentMismatch, Msg: "valor pago menor que o valor do ingresso"}
		}
		if AnyToString(paymentData["external_reference"]) != guest.QRHash {
			return PaymentStatusResult{}, &GatewayError{Kind: ErrPaymentMismatch, Msg: "referência externa divergente do ingresso"}
		}
		if AnyToString(paymentData["collector_id"]) != account.MPUserID {
			return PaymentStatusResult{}, &GatewayError{Kind: ErrPaymentMismatch, Msg: "recebedor (collector_id) divergente do dono da festa"}
		}
		if lm, ok := paymentData["live_mode"].(bool); ok && lm != expectedLiveMode {
			return PaymentStatusResult{}, &GatewayError{Kind: ErrPaymentMismatch, Msg: "ambiente (live_mode) divergente da configuração da aplicação"}
		}
		return PaymentStatusResult{Status: "PAID", RawStatus: rawStatus, AmountCents: amountCents}, nil
	}

	switch rawStatus {
	case "refunded", "charged_back":
		return PaymentStatusResult{Status: "REFUNDED", RawStatus: rawStatus, AmountCents: amountCents}, nil
	case "cancelled", "rejected":
		return PaymentStatusResult{Status: "EXPIRED", RawStatus: rawStatus, AmountCents: amountCents}, nil
	default:
		return PaymentStatusResult{Status: "PENDING", RawStatus: rawStatus, AmountCents: amountCents}, nil
	}
}

// VerifyMercadoPagoWebhookSignature validates Mercado Pago's x-signature header.
func VerifyMercadoPagoWebhookSignature(xSignature, xRequestID, dataID, secret string, toleranceSeconds int) bool {
	if secret == "" || xSignature == "" {
		return false
	}
	parts := make(map[string]string)
	for _, seg := range strings.Split(xSignature, ",") {
		kv := strings.SplitN(seg, "=", 2)
		if len(kv) != 2 {
			continue
		}
		parts[strings.TrimSpace(kv[0])] = strings.TrimSpace(kv[1])
	}
	tsRaw := parts["ts"]
	v1Hex := parts["v1"]
	if tsRaw == "" || v1Hex == "" {
		return false
	}
	tsVal, err := strconv.ParseInt(tsRaw, 10, 64)
	if err != nil {
		return false
	}
	tsSeconds := float64(tsVal)
	if tsVal > 1_000_000_000_000 {
		tsSeconds = float64(tsVal) / 1000.0
	}
	if toleranceSeconds > 0 && math.Abs(float64(time.Now().Unix())-tsSeconds) > float64(toleranceSeconds) {
		return false
	}

	var manifest strings.Builder
	if dataID != "" {
		manifest.WriteString("id:")
		manifest.WriteString(strings.ToLower(dataID))
		manifest.WriteByte(';')
	}
	if xRequestID != "" {
		manifest.WriteString("request-id:")
		manifest.WriteString(xRequestID)
		manifest.WriteByte(';')
	}
	manifest.WriteString("ts:")
	manifest.WriteString(tsRaw)
	manifest.WriteByte(';')

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(manifest.String()))
	expected := strings.ToLower(hex.EncodeToString(mac.Sum(nil)))
	givenBytes, err1 := hex.DecodeString(strings.ToLower(v1Hex))
	expBytes, err2 := hex.DecodeString(expected)
	if err1 != nil || err2 != nil {
		return false
	}
	return hmac.Equal(givenBytes, expBytes)
}

func ValidateCPForCNPJ(doc string) (bool, string, string) {
	var b strings.Builder
	for _, r := range doc {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	digits := b.String()
	if len(digits) == 11 && isValidCPF(digits) {
		return true, "CPF", digits
	}
	if len(digits) == 14 && isValidCNPJ(digits) {
		return true, "CNPJ", digits
	}
	return false, "", digits
}

func allDigitsEqual(digits string) bool {
	if digits == "" {
		return true
	}
	first := digits[0]
	for i := 1; i < len(digits); i++ {
		if digits[i] != first {
			return false
		}
	}
	return true
}

func isValidCPF(digits string) bool {
	if len(digits) != 11 || allDigitsEqual(digits) {
		return false
	}
	for _, pos := range []int{9, 10} {
		sum := 0
		for i := 0; i < pos; i++ {
			sum += int(digits[i]-'0') * ((pos + 1) - i)
		}
		expected := ((sum * 10) % 11) % 10
		if int(digits[pos]-'0') != expected {
			return false
		}
	}
	return true
}

func isValidCNPJ(digits string) bool {
	if len(digits) != 14 || allDigitsEqual(digits) {
		return false
	}
	w1 := []int{5, 4, 3, 2, 9, 8, 7, 6, 5, 4, 3, 2}
	w2 := []int{6, 5, 4, 3, 2, 9, 8, 7, 6, 5, 4, 3, 2}
	for idx, weights := range [][]int{w1, w2} {
		pos := 12 + idx
		sum := 0
		for i := 0; i < pos; i++ {
			sum += int(digits[i]-'0') * weights[i]
		}
		rem := sum % 11
		expected := 0
		if rem >= 2 {
			expected = 11 - rem
		}
		if int(digits[pos]-'0') != expected {
			return false
		}
	}
	return true
}

func SplitFullName(fullName string) (string, string) {
	fields := strings.Fields(strings.TrimSpace(fullName))
	if len(fields) == 0 {
		return "Convidado", "Entriq"
	}
	first := fields[0]
	if len(first) > 60 {
		first = first[:60]
	}
	last := first
	if len(fields) > 1 {
		last = strings.Join(fields[1:], " ")
		if len(last) > 60 {
			last = last[:60]
		}
	}
	return first, last
}

// FeeBreakdown represents the fee split passed to the buyer on Mercado Pago Pix
// checkouts so the organizer receives 100% of NetCents.
type FeeBreakdown struct {
	NetCents         int64
	PlatformFeeCents int64
	PixFeeCents      int64
	ServiceFeeCents  int64
	TotalChargeCents int64
}

// CalculateMercadoPagoBreakdown computes the total Pix charge and service fee
// passed to the buyer given the net ticket amount (netCents), platform fee
// percentage (application_fee), and Mercado Pago Pix fee percentage (e.g. 0.99).
func CalculateMercadoPagoBreakdown(netCents int64, platformFeePercent, pixFeePercent float64) FeeBreakdown {
	if netCents <= 0 {
		return FeeBreakdown{}
	}
	if platformFeePercent < 0 {
		platformFeePercent = 0
	}
	if pixFeePercent < 0 || pixFeePercent >= 50 {
		pixFeePercent = 0
	}
	platformCents := computeFeeCents(netCents, platformFeePercent)
	denom := 1.0 - (pixFeePercent / 100.0)
	var totalCents int64
	if denom > 0 {
		totalCents = int64(math.Ceil(float64(netCents+platformCents)/denom - 1e-9))
	} else {
		totalCents = netCents + platformCents
	}
	if totalCents < netCents+platformCents {
		totalCents = netCents + platformCents
	}
	serviceFeeCents := totalCents - netCents
	pixFeeCents := serviceFeeCents - platformCents
	return FeeBreakdown{
		NetCents:         netCents,
		PlatformFeeCents: platformCents,
		PixFeeCents:      pixFeeCents,
		ServiceFeeCents:  serviceFeeCents,
		TotalChargeCents: totalCents,
	}
}

// EffectiveServiceFeePercent returns the buyer-paid service fee as a percentage
// of the net ticket amount, rounded to 2 decimal places.
func EffectiveServiceFeePercent(bd FeeBreakdown) float64 {
	if bd.NetCents <= 0 || bd.ServiceFeeCents <= 0 {
		return 0
	}
	return math.Round(float64(bd.ServiceFeeCents)/float64(bd.NetCents)*10000) / 100
}

func computeFeeCents(amountCents int64, feePercent float64) int64 {
	if feePercent <= 0 || amountCents <= 0 {
		return 0
	}
	fee := int64(math.Round(float64(amountCents) * feePercent / 100.0))
	if fee <= 0 || fee >= amountCents {
		return 0
	}
	return fee
}

func formatMPExpiration(dt time.Time) string {
	loc := time.FixedZone("BRT", -3*3600)
	if brt, err := time.LoadLocation("America/Sao_Paulo"); err == nil {
		loc = brt
	}
	return dt.In(loc).Format("2006-01-02T15:04:05.000-07:00")
}

func isValidMPTicketURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "mercadopago.com.br" || strings.HasSuffix(host, ".mercadopago.com.br") ||
		host == "mercadopago.com" || strings.HasSuffix(host, ".mercadopago.com")
}

func mapMPPaymentError(status int, body string) error {
	lower := strings.ToLower(body)
	if strings.Contains(lower, "user_allowed_only_in_test") {
		return &GatewayError{Kind: ErrInvalidPayer, Msg: "A conta Mercado Pago conectada é uma conta de teste (sandbox): o e-mail do comprador também precisa ser de uma conta de teste (@testuser.com)."}
	}
	if strings.Contains(lower, "same_user") || strings.Contains(lower, "cannot pay to yourself") ||
		(strings.Contains(lower, "collector") && strings.Contains(lower, "payer")) {
		return &GatewayError{Kind: ErrSelfPayment, Msg: "O Mercado Pago não permite pagar uma cobrança usando a mesma conta do recebedor."}
	}
	if status == http.StatusBadRequest && (strings.Contains(lower, "identification") || strings.Contains(lower, "email") || strings.Contains(lower, "payer")) {
		return &GatewayError{Kind: ErrInvalidPayer, Msg: "Dados do pagador (E-mail ou CPF/CNPJ) rejeitados pelo Mercado Pago."}
	}
	return fmt.Errorf("erro ao comunicar com o Mercado Pago (HTTP %d)", status)
}

func AnyToString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(t, 10)
	case int:
		return strconv.Itoa(t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

func fallbackStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func (c *MercadoPagoClient) doJSON(ctx context.Context, method, endpoint, bearer, idempotencyKey string, payload any, out any) error {
	var bodyReader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if idempotencyKey != "" {
		req.Header.Set("X-Idempotency-Key", idempotencyKey)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("status %d: %s", resp.StatusCode, string(body))
	}
	if out != nil {
		return json.Unmarshal(body, out)
	}
	return nil
}
