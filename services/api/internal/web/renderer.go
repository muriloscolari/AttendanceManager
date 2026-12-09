package web

import (
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/flosch/pongo2/v6"
	"github.com/muriloscolari/attendancemanager/api/internal/auth"
	"github.com/muriloscolari/attendancemanager/api/internal/config"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
	"github.com/muriloscolari/attendancemanager/api/internal/security"
)

var startupStaticVersion = fmt.Sprintf("%d", time.Now().Unix())

func init() {
	if !pongo2.FilterExists("maps_url") {
		_ = pongo2.RegisterFilter("maps_url", func(in *pongo2.Value, _ *pongo2.Value) (*pongo2.Value, *pongo2.Error) {
			return pongo2.AsValue(GoogleMapsURL(in.String())), nil
		})
	}
	if !pongo2.FilterExists("tojson") {
		_ = pongo2.RegisterFilter("tojson", func(in *pongo2.Value, _ *pongo2.Value) (*pongo2.Value, *pongo2.Error) {
			// json.Marshal já escapa <, > e &, mas NÃO escapa aspas simples.
			// Como o resultado é marcado como "safe", ele é injetado cru no HTML;
			// dentro de um atributo com aspas simples isso permitiria quebrar o
			// atributo e injetar markup (XSS armazenado). Escapamos também ' e
			// os separadores de linha Unicode para tornar o filtro seguro em
			// qualquer contexto de atributo ou <script>.
			return pongo2.AsSafeValue(htmlSafeJSON(in.Interface())), nil
		})
	}
	if !pongo2.FilterExists("brl") {
		_ = pongo2.RegisterFilter("brl", func(in *pongo2.Value, _ *pongo2.Value) (*pongo2.Value, *pongo2.Error) {
			return pongo2.AsValue(strings.ReplaceAll(fmt.Sprintf("%.2f", in.Float()), ".", ",")), nil
		})
	}
}

// htmlSafeJSON serializes v to JSON that is safe to embed raw in HTML
// attributes (single- or double-quoted) and <script> blocks.
func htmlSafeJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	r := strings.NewReplacer(
		"<", `\u003c`,
		">", `\u003e`,
		"&", `\u0026`,
		"'", `\u0027`,
		"\u2028", `\u2028`,
		"\u2029", `\u2029`,
	)
	return r.Replace(string(b))
}

// GoogleMapsURL builds a Google Maps search URL for a free-form location.
func GoogleMapsURL(location string) string {
	location = strings.TrimSpace(location)
	if location == "" {
		return ""
	}
	return "https://www.google.com/maps/search/?api=1&query=" + url.QueryEscape(location)
}

type FlashMessage struct {
	Category string
	Message  string
}

const flashCookieName = "qrpass_flash"

func AddFlash(w http.ResponseWriter, category, message string, secure bool) {
	items := []FlashMessage{{Category: category, Message: message}}
	b, _ := json.Marshal(items)
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // clearing a flash cookie //nolint:gosec // Secure is configured by the caller
		Name:     flashCookieName,
		Value:    base64.RawURLEncoding.EncodeToString(b),
		Path:     "/",
		MaxAge:   60,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
}

func PopFlashes(w http.ResponseWriter, r *http.Request, secure bool) []FlashMessage {
	c, err := r.Cookie(flashCookieName)
	if err != nil || c.Value == "" {
		return nil
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // flash cookie is intentionally cleared
		Name:     flashCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return nil
	}
	var items []FlashMessage
	_ = json.Unmarshal(raw, &items)
	return items
}

type UserView struct {
	ID        int64
	Username  string
	Name      string
	FirstName string
	LastName  string
	Email     string
	TaxID     string
	Cellphone string
}

type PartyView struct {
	ID                  int64
	Name                string
	PartyCode           string
	LogoFilename        string
	ShareableLinkID     string
	PublicDescription   string
	ShowGuestCount      bool
	ShareCode           string
	TicketPrice         float64
	AllowPublicPurchase bool
	Location            string
	EventDateISO        string
	FormattedDate       string
	FormattedTime       string
	InviteFont          string
}

func ToPartyView(p models.Party) PartyView {
	pv := PartyView{
		ID:                  p.ID,
		Name:                p.Name,
		PartyCode:           p.PartyCode,
		ShareableLinkID:     p.ShareableLinkID,
		ShowGuestCount:      p.ShowGuestCount,
		ShareCode:           p.ShareCode,
		TicketPrice:         p.TicketPriceFloat(),
		AllowPublicPurchase: p.AllowPublicPurchase,
		EventDateISO:        p.EventDateISO(),
		FormattedDate:       p.FormattedDate(),
		FormattedTime:       p.FormattedTime(),
		InviteFont:          p.InviteFont,
	}
	if p.LogoFilename != nil {
		pv.LogoFilename = *p.LogoFilename
	}
	if p.PublicDescription != nil {
		pv.PublicDescription = *p.PublicDescription
	}
	if p.Location != nil {
		pv.Location = *p.Location
	}
	return pv
}

type GuestView struct {
	ID                int64
	Name              string
	SafeName          string
	QRHash            string
	QRImageURL        string
	PixQRCodeURL      string
	PixEMVCode        string
	PaymentStatus     string
	PaymentChargeID   string
	PurchaseLinkID    string
	PurchasedByUserID int64
	Party             PartyView
}

type InvitationView struct {
	Name               string
	QRImageURL         string
	PaymentStatus      string
	PaymentStatusLabel string
	PaymentChargeID    string
	Entered            bool
	PartyName          string
	PartyLogoFilename  string
	PartyFormattedDate string
	PartyLocation      string
	DownloadFilename   string
	Party              PartyView
}

type Renderer struct {
	set   *pongo2.TemplateSet
	cfg   config.Config
	brLoc *time.Location
}

func NewRendererFromFS(tplFS embed.FS, cfg config.Config, brLoc *time.Location) (*Renderer, error) {
	sub, err := fs.Sub(tplFS, "web/templates")
	if err != nil {
		return nil, err
	}
	loader := pongo2.NewFSLoader(sub)
	set := pongo2.NewSet("qrpass", loader)
	return &Renderer{set: set, cfg: cfg, brLoc: brLoc}, nil
}

func NewRendererFromDir(dir string, cfg config.Config, brLoc *time.Location) *Renderer {
	loader := pongo2.MustNewLocalFileSystemLoader(filepath.Clean(dir))
	set := pongo2.NewSet("qrpass", loader)
	return &Renderer{set: set, cfg: cfg, brLoc: brLoc}
}

func (r *Renderer) Render(w http.ResponseWriter, req *http.Request, name string, data map[string]any) {
	tpl, err := r.set.FromCache(name)
	if err != nil {
		http.Error(w, "Template error: "+err.Error(), http.StatusInternalServerError)
		return
	}

	ctx := pongo2.Context{}
	for k, v := range data {
		ctx[k] = v
	}

	user := auth.UserFromContext(req.Context())
	ctx["is_authenticated"] = user != nil
	if user != nil {
		taxID := ""
		if user.TaxID != nil {
			taxID = *user.TaxID
		}
		cellphone := ""
		if user.Cellphone != nil {
			cellphone = *user.Cellphone
		}
		hasActiveMP := false
		if v, ok := data["has_active_mercadopago"].(bool); ok {
			hasActiveMP = v
		}
		ctx["current_user"] = map[string]any{
			"ID":                     user.ID,
			"id":                     user.ID,
			"Username":               user.DisplayName(),
			"username":               user.DisplayName(),
			"Name":                   user.DisplayName(),
			"name":                   user.DisplayName(),
			"FirstName":              user.FirstName,
			"first_name":             user.FirstName,
			"LastName":               user.LastName,
			"last_name":              user.LastName,
			"Email":                  user.Email,
			"email":                  user.Email,
			"TaxID":                  taxID,
			"tax_id":                 taxID,
			"Cellphone":              cellphone,
			"cellphone":              cellphone,
			"has_active_mercadopago": hasActiveMP,
		}
	}
	if _, ok := ctx["csrf_token"]; !ok {
		ctx["csrf_token"] = security.EnsureCSRFCookie(w, req, r.cfg.SecretKey, r.cfg.SessionCookieSecure)
	}
	ctx["turnstile_enabled"] = r.cfg.IsTurnstileEnabled()
	ctx["turnstile_site_key"] = r.cfg.TurnstileSiteKey
	ctx["google_oauth_enabled"] = r.cfg.IsGoogleOAuthEnabled()
	ctx["current_year"] = time.Now().In(r.brLoc).Year()
	ctx["cache_bust"] = time.Now().Unix() % 1000
	ctx["static_version"] = startupStaticVersion
	ctx["external_base"] = r.ExternalBaseURL(req)
	ctx["current_path"] = req.URL.Path
	if _, ok := ctx["flash_messages"]; !ok {
		ctx["flash_messages"] = PopFlashes(w, req, r.cfg.SessionCookieSecure)
	}
	if _, ok := ctx["next_query"]; !ok {
		if safe := security.SafeRedirectTarget(req.URL.Query().Get("next"), req.Host, ""); safe != "" {
			ctx["next_query"] = "?next=" + url.QueryEscape(safe)
		} else {
			ctx["next_query"] = ""
		}
	}

	out, err := tpl.Execute(ctx)
	if err != nil {
		http.Error(w, "Template exec error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(out))
}

func (r *Renderer) ExternalBaseURL(req *http.Request) string {
	if r != nil && r.cfg.PublicBaseURL != "" {
		return r.cfg.PublicBaseURL
	}
	trustProxy := r != nil && r.cfg.TrustProxyCount > 0
	return externalBaseURL(req, trustProxy)
}

func ExternalBaseURL(r *http.Request) string {
	return externalBaseURL(r, false)
}

func externalBaseURL(r *http.Request, trustProxy bool) string {
	scheme := "http"
	if r.TLS != nil || (trustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}
