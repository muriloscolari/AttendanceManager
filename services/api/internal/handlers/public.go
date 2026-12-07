package handlers

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
	"github.com/muriloscolari/attendancemanager/api/internal/repository"
	"github.com/muriloscolari/attendancemanager/api/internal/web"
)

func (s *Server) handlePublicPartyPage(w http.ResponseWriter, r *http.Request) {
	linkID := chi.URLParam(r, "shareableLinkID")
	party, err := s.Repo.GetPartyByShareableLink(r.Context(), linkID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	stats, err := s.Repo.GetPartyStats(r.Context(), party.ID)
	if err != nil {
		http.Error(w, "Erro ao carregar estatísticas", http.StatusInternalServerError)
		return
	}
	tiers, _ := s.Repo.ListTicketTiersWithStatus(r.Context(), party.ID, time.Now().UTC())
	tierMaps := make([]map[string]any, 0, len(tiers))
	for _, t := range tiers {
		if t.AvailabilityState == models.TierStateInactive {
			continue
		}
		tierMaps = append(tierMaps, map[string]any{
			"id":                 t.ID,
			"name":               t.Name,
			"price_display":      strings.ReplaceAll(fmt.Sprintf("%.2f", t.PriceFloat()), ".", ","),
			"price_cents":        t.PriceCents,
			"availability_state": t.AvailabilityState,
			"remaining":          t.Remaining,
		})
	}
	cupom := repository.NormalizeCouponCode(r.URL.Query().Get("cupom"))
	buyQuery := ""
	if cupom != "" {
		buyQuery = "?cupom=" + url.QueryEscape(cupom)
	}
	var mapsURL string
	if party.Location != nil && *party.Location != "" {
		mapsURL = "https://www.google.com/maps/search/?api=1&query=" + url.QueryEscape(*party.Location)
	}

	s.Renderer.Render(w, r, "public_party_card.html", map[string]any{
		"party":               partyToMap(*party),
		"stats":               stats,
		"tiers":               tierMaps,
		"has_tiers":           len(tierMaps) > 0,
		"cupom":               cupom,
		"buy_query":           buyQuery,
		"google_maps_url":     mapsURL,
		"hide_mobile_scanner": false,
	})
}

func (s *Server) handlePublicScanner(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		if !s.verifyTurnstile(r) {
			s.Renderer.Render(w, r, "scanner_login.html", map[string]any{
				"hide_mobile_scanner": true,
				"flash_messages":      []web.FlashMessage{{Category: "danger", Message: "Falha na verificação anti-bot. Tente novamente."}},
			})
			return
		}
		code := strings.ToUpper(strings.TrimSpace(r.FormValue("party_code")))
		if party, err := s.Repo.GetPartyByCode(r.Context(), code); err == nil {
			s.setScannerCookie(w, code)
			s.Renderer.Render(w, r, "scanner.html", map[string]any{
				"party":               partyToMap(*party),
				"hide_mobile_scanner": true,
			})
			return
		}
		s.Renderer.Render(w, r, "scanner_login.html", map[string]any{
			"hide_mobile_scanner": true,
			"flash_messages":      []web.FlashMessage{{Category: "danger", Message: "Código da festa inválido."}},
		})
		return
	}

	if code := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("party_code"))); code != "" {
		if party, err := s.Repo.GetPartyByCode(r.Context(), code); err == nil {
			s.setScannerCookie(w, code)
			s.Renderer.Render(w, r, "scanner.html", map[string]any{
				"party":               partyToMap(*party),
				"hide_mobile_scanner": true,
			})
			return
		}
		s.Renderer.Render(w, r, "scanner_login.html", map[string]any{
			"hide_mobile_scanner": true,
			"flash_messages":      []web.FlashMessage{{Category: "danger", Message: "Código da festa inválido."}},
		})
		return
	}

	if c, err := r.Cookie("party_code"); err == nil && c.Value != "" {
		if party, err := s.Repo.GetPartyByCode(r.Context(), c.Value); err == nil {
			s.Renderer.Render(w, r, "scanner.html", map[string]any{
				"party":               partyToMap(*party),
				"hide_mobile_scanner": true,
			})
			return
		}
	}

	s.Renderer.Render(w, r, "scanner_login.html", map[string]any{
		"hide_mobile_scanner": true,
	})
}

func (s *Server) handleForgetScanner(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // flags set explicitly below
		Name:     "party_code",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.Cfg.SessionCookieSecure,
	})
	web.AddFlash(w, "info", "Você se desconectou do scanner.", s.Cfg.SessionCookieSecure)
	http.Redirect(w, r, "/scanner", http.StatusFound)
}

func (s *Server) setScannerCookie(w http.ResponseWriter, code string) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // flags set explicitly below
		Name:     "party_code",
		Value:    code,
		Path:     "/",
		MaxAge:   30 * 24 * 60 * 60,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.Cfg.SessionCookieSecure,
	})
}
