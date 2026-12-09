package handlers

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/muriloscolari/attendancemanager/api/internal/auth"
	"github.com/muriloscolari/attendancemanager/api/internal/storage"
	"github.com/muriloscolari/attendancemanager/api/internal/web"
)

func (s *Server) handleQuickStart(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	step := 1
	if rawStep := strings.TrimSpace(r.URL.Query().Get("step")); rawStep != "" {
		if parsed, err := strconv.Atoi(rawStep); err == nil && parsed >= 1 && parsed <= 4 {
			step = parsed
		}
	}

	mpAcc, err := s.Repo.GetMercadoPagoAccountByUserID(r.Context(), user.ID)
	hasActiveMP := err == nil && mpAcc != nil && mpAcc.IsActive
	mpAccountLabel := ""
	if hasActiveMP {
		mpAccountLabel = mpAcc.Label()
	}

	s.Renderer.Render(w, r, "quickstart.html", map[string]any{
		"initial_step":            step,
		"has_active_mercadopago":  hasActiveMP,
		"mp_account_label":        mpAccountLabel,
		"mp_configured":           s.MercadoPago != nil && s.MercadoPago.IsOAuthConfigured(),
		"active_payment_provider": s.Cfg.PaymentProvider,
		"platform_fee_percent":    s.Cfg.MercadoPagoPlatformFeePercent,
		"pix_fee_percent":         s.Cfg.MercadoPagoPixFeePercent,
	})
}

func (s *Server) handleQuickStartSkip(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if err := s.Repo.MarkOnboardingCompleted(r.Context(), user.ID); err != nil {
		http.Error(w, "Erro ao atualizar onboarding", http.StatusInternalServerError)
		return
	}
	web.AddFlash(w, "info", "Quick Start pulado. Você pode acessá-lo quando quiser no Dashboard.", s.Cfg.SessionCookieSecure)
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}

func truncateRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

func (s *Server) handleQuickStartComplete(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if err := r.ParseMultipartForm(12 << 20); err != nil { //nolint:gosec // bounded by MaxBodyMiddleware
		web.AddFlash(w, "danger", "Não foi possível processar os dados enviados.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/quickstart", http.StatusFound)
		return
	}

	partyName := strings.TrimSpace(r.FormValue("party_name"))
	if partyName == "" || len(partyName) > 120 {
		web.AddFlash(w, "danger", "Informe o nome do evento (até 120 caracteres).", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/quickstart", http.StatusFound)
		return
	}

	var eventDate *time.Time
	if rawDate := strings.TrimSpace(r.FormValue("event_date")); rawDate != "" {
		if t, err := time.Parse("2006-01-02", rawDate); err == nil {
			eventDate = &t
		}
	}
	var eventTime *string
	if rawTime := strings.TrimSpace(r.FormValue("event_time")); rawTime != "" {
		if t, err := time.Parse("15:04", rawTime); err == nil {
			formatted := t.Format("15:04")
			eventTime = &formatted
		}
	}

	var locPtr *string
	if loc := strings.TrimSpace(r.FormValue("location")); loc != "" {
		loc = truncateRunes(loc, 255)
		locPtr = &loc
	}
	var descPtr *string
	if desc := strings.TrimSpace(r.FormValue("public_description")); desc != "" {
		desc = truncateRunes(desc, 2000)
		descPtr = &desc
	}

	var priceCents int64
	ticketMode := strings.TrimSpace(r.FormValue("ticket_mode"))
	if ticketMode == "paid" {
		rawPrice := strings.ReplaceAll(strings.TrimSpace(r.FormValue("ticket_price")), ",", ".")
		f, err := strconv.ParseFloat(rawPrice, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 || f > 1000000 {
			http.Error(w, "Informe um preço de ingresso válido maior que R$ 0,00.", http.StatusBadRequest)
			return
		}
		priceCents = int64(math.Round(f * 100))
		if priceCents <= 0 {
			http.Error(w, "Informe um preço de ingresso válido maior que R$ 0,00.", http.StatusBadRequest)
			return
		}
	}
	allowPublicPurchase := r.FormValue("allow_public_purchase") == "on" || r.FormValue("allow_public_purchase") == "true" || r.FormValue("allow_public_purchase") == "1"
	mpWarning := false
	if s.Cfg.PaymentProvider == "mercadopago" && priceCents > 0 && allowPublicPurchase {
		acc, accErr := s.Repo.GetMercadoPagoAccountByUserID(r.Context(), user.ID)
		if accErr != nil || acc == nil || !acc.IsActive {
			allowPublicPurchase = false
			mpWarning = true
		}
	}

	party, err := s.Repo.CreateParty(r.Context(), partyName, user.ID)
	if err != nil {
		http.Error(w, "Erro ao criar evento", http.StatusInternalServerError)
		return
	}

	if err := s.Repo.UpdatePartyDetails(r.Context(), party.ID, partyName, descPtr, locPtr, priceCents, allowPublicPurchase, eventDate, eventTime, nil); err != nil {
		web.AddFlash(w, "warning", "Evento criado, mas alguns detalhes opcionais não foram salvos.", s.Cfg.SessionCookieSecure)
	}
	if mpWarning {
		web.AddFlash(w, "warning", "Conecte sua conta Mercado Pago nas Configurações para habilitar a compra pública de ingressos pagos.", s.Cfg.SessionCookieSecure)
	}

	if file, _, fErr := r.FormFile("logo"); fErr == nil {
		defer func() { _ = file.Close() }()
		if raw, rErr := io.ReadAll(io.LimitReader(file, (10<<20)+1)); rErr == nil {
			if len(raw) > 10<<20 {
				web.AddFlash(w, "warning", "Evento criado, mas a imagem ultrapassa o limite de 10 MB e foi ignorada.", s.Cfg.SessionCookieSecure)
			} else if compressed, outExt, contentType, cErr := storage.CompressAndValidateImage(raw); cErr == nil {
				randBytes := make([]byte, 16)
				_, _ = rand.Read(randBytes)
				finalFilename := fmt.Sprintf("%d_%s.%s", party.ID, hex.EncodeToString(randBytes), outExt)
				key := s.Cfg.PartyLogosFolder + "/" + finalFilename
				if uErr := s.Storage.Upload(r.Context(), key, compressed, contentType); uErr == nil {
					if dbErr := s.Repo.UpdatePartyLogo(r.Context(), party.ID, finalFilename); dbErr != nil {
						_ = s.Storage.Delete(r.Context(), key)
					}
				}
			} else {
				web.AddFlash(w, "warning", "Evento criado, mas a imagem não pôde ser processada (use PNG, JPG, WebP, GIF, BMP ou TIFF).", s.Cfg.SessionCookieSecure)
			}
		}
	}

	_ = s.Repo.MarkOnboardingCompleted(r.Context(), user.ID)
	web.AddFlash(w, "success", fmt.Sprintf(`Evento "%s" criado! Você pode fazer customizações avançadas aqui.`, partyName), s.Cfg.SessionCookieSecure)
	http.Redirect(w, r, fmt.Sprintf("/party/%d", party.ID), http.StatusFound) //nolint:gosec // party.ID is an integer
}
