package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/muriloscolari/attendancemanager/api/internal/auth"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
	"github.com/muriloscolari/attendancemanager/api/internal/payment"
	"github.com/muriloscolari/attendancemanager/api/internal/repository"
	"github.com/muriloscolari/attendancemanager/api/internal/security"
	"github.com/muriloscolari/attendancemanager/api/internal/web"
)

func partyToMap(p models.Party) map[string]any {
	logo := ""
	if p.LogoFilename != nil {
		logo = *p.LogoFilename
	}
	desc := ""
	if p.PublicDescription != nil {
		desc = *p.PublicDescription
	}
	loc := ""
	if p.Location != nil {
		loc = *p.Location
	}
	salesPausedUntil := ""
	if p.SalesPausedUntil != nil {
		salesPausedUntil = p.SalesPausedUntil.Format(time.RFC3339)
	}
	m := map[string]any{
		"id":                    p.ID,
		"name":                  p.Name,
		"party_code":            p.PartyCode,
		"user_id":               p.UserID,
		"logo_filename":         logo,
		"shareable_link_id":     p.ShareableLinkID,
		"public_description":    desc,
		"show_guest_count":      p.ShowGuestCount,
		"share_code":            p.ShareCode,
		"ticket_price":          p.TicketPriceFloat(),
		"allow_public_purchase": p.AllowPublicPurchase,
		"location":              loc,
		"event_date":            p.EventDate != nil,
		"event_time":            p.EventTime != nil && *p.EventTime != "",
		"formatted_date":        p.FormattedDate(),
		"formatted_time":        p.FormattedTime(),
		"EventDateISO":          p.EventDateISO(),
		"FormattedDate":         p.FormattedDate(),
		"FormattedTime":         p.FormattedTime(),
		"PublicDescription":     desc,
		"Name":                  p.Name,
		"invite_font":           p.InviteFont,
		"sales_paused":          p.SalesPausedAt(time.Now()),
		"sales_paused_until":    salesPausedUntil,
	}
	if p.MaxGuests != nil {
		m["max_guests"] = fmt.Sprintf("%d", *p.MaxGuests)
	}
	return m
}

func (s *Server) handleLanding(w http.ResponseWriter, r *http.Request) {
	if auth.UserFromContext(r.Context()) != nil {
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}
	bd := payment.CalculateMercadoPagoBreakdown(10000, s.Cfg.MercadoPagoPlatformFeePercent, s.Cfg.MercadoPagoPixFeePercent)
	effPct := payment.EffectiveServiceFeePercent(bd)
	s.Renderer.Render(w, r, "landing.html", map[string]any{
		"platform_fee_percent":  s.Cfg.MercadoPagoPlatformFeePercent,
		"pix_fee_percent":       s.Cfg.MercadoPagoPixFeePercent,
		"effective_fee_percent": effPct,
		"example_fee_display":   strings.ReplaceAll(fmt.Sprintf("R$ %.2f", float64(bd.ServiceFeeCents)/100.0), ".", ","),
		"example_total_display": strings.ReplaceAll(fmt.Sprintf("R$ %.2f", float64(bd.TotalChargeCents)/100.0), ".", ","),
	})
}

func (s *Server) handleAbout(w http.ResponseWriter, r *http.Request) {
	s.Renderer.Render(w, r, "about.html", nil)
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	owned, err := s.Repo.ListOwnedParties(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "Erro ao carregar festas", http.StatusInternalServerError)
		return
	}
	collab, err := s.Repo.ListCollaboratedParties(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "Erro ao carregar colaborações", http.StatusInternalServerError)
		return
	}
	if user.OnboardingCompletedAt == nil && len(owned) == 0 && len(collab) == 0 && r.URL.Query().Get("manual") != "1" {
		http.Redirect(w, r, "/quickstart", http.StatusFound)
		return
	}

	ownedMaps := make([]map[string]any, 0, len(owned))
	for _, p := range owned {
		pm := partyToMap(p)
		if count, err := s.Repo.CountGuests(r.Context(), p.ID); err == nil {
			pm["guest_count"] = count
		}
		ownedMaps = append(ownedMaps, pm)
	}
	collabMaps := make([]map[string]any, 0, len(collab))
	for _, p := range collab {
		pm := partyToMap(p)
		if count, err := s.Repo.CountGuests(r.Context(), p.ID); err == nil {
			pm["guest_count"] = count
		}
		if owner, err := s.Repo.GetUserByID(r.Context(), p.UserID); err == nil {
			pm["owner"] = map[string]any{"username": owner.DisplayName()}
		}
		collabMaps = append(collabMaps, pm)
	}

	mpAcc, err := s.Repo.GetMercadoPagoAccountByUserID(r.Context(), user.ID)
	hasActiveMP := err == nil && mpAcc != nil && mpAcc.IsActive
	mpAccountLabel := ""
	if hasActiveMP {
		mpAccountLabel = mpAcc.Label()
	}

	s.Renderer.Render(w, r, "dashboard.html", map[string]any{
		"owned_parties":           ownedMaps,
		"collaborated_parties":    collabMaps,
		"is_dashboard":            true,
		"active_payment_provider": s.Cfg.PaymentProvider,
		"mp_configured":           s.MercadoPago != nil && s.MercadoPago.IsOAuthConfigured(),
		"has_active_mercadopago":  hasActiveMP,
		"mp_account_label":        mpAccountLabel,
	})
}

func (s *Server) handleMyInvitations(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	tickets, err := s.Repo.ListUserPurchasedTickets(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "Erro ao carregar ingressos", http.StatusInternalServerError)
		return
	}

	paymentLabels := map[string]string{
		"paid":                 "Pago",
		"pending":              "Pendente",
		"pending_owner_invite": "Pendente",
		"not_applicable":       "Gratuito",
		"failed":               "Falhou",
		"refunded":             "Estornado",
	}

	invs := make([]map[string]any, 0, len(tickets))
	for _, t := range tickets {
		party, err := s.Repo.GetPartyByID(r.Context(), t.Guest.PartyID)
		if err != nil {
			continue
		}
		pm := partyToMap(*party)
		label := paymentLabels[t.Guest.PaymentStatus]
		if label == "" {
			label = t.Guest.PaymentStatus
		}
		chargeID := ""
		if t.Guest.PaymentChargeID != nil {
			chargeID = *t.Guest.PaymentChargeID
		}
		payToken := ""
		if t.Guest.PaymentToken != nil {
			payToken = *t.Guest.PaymentToken
		}
		invs = append(invs, map[string]any{
			"name":               t.Guest.Name,
			"qr_image_url":       fmt.Sprintf("/party/qr/%s.png", t.Guest.QRHash),
			"payment_status":     t.Guest.PaymentStatus,
			"PaymentStatusLabel": label,
			"payment_provider":   t.Guest.PaymentProvider,
			"payment_charge_id":  chargeID,
			"payment_token":      payToken,
			"order_public_token": derefString(t.OrderPublicToken),
			"entered":            t.Guest.Entered,
			"party":              pm,
			"PartyFormattedDate": party.FormattedDate(),
			"DownloadFilename":   fmt.Sprintf("ingresso_%s_%s.png", party.Name, t.Guest.Name),
		})
	}

	s.Renderer.Render(w, r, "my_invitations.html", map[string]any{
		"invitations": invs,
	})
}

func (s *Server) handleCompleteProfile(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if r.Method == http.MethodPost {
		firstName := strings.TrimSpace(r.FormValue("first_name"))
		lastName := strings.TrimSpace(r.FormValue("last_name"))
		if firstName == "" && lastName == "" {
			firstName, lastName = user.FirstName, user.LastName
		}
		taxID := strings.TrimSpace(r.FormValue("tax_id"))
		cellphone := strings.TrimSpace(r.FormValue("cellphone"))

		if firstName == "" || lastName == "" || len(firstName) > 80 || len(lastName) > 80 {
			s.Renderer.Render(w, r, "complete_profile.html", map[string]any{
				"flash_messages": []web.FlashMessage{{Category: "danger", Message: "Informe nome e sobrenome válidos."}},
			})
			return
		}
		if taxID == "" || cellphone == "" {
			s.Renderer.Render(w, r, "complete_profile.html", map[string]any{
				"flash_messages": []web.FlashMessage{{Category: "danger", Message: "CPF e Telefone são obrigatórios."}},
			})
			return
		}
		if !isAllDigits(taxID) || (len(taxID) != 11 && len(taxID) != 14) {
			s.Renderer.Render(w, r, "complete_profile.html", map[string]any{
				"flash_messages": []web.FlashMessage{{Category: "danger", Message: "CPF/CNPJ inválido. Digite apenas números."}},
			})
			return
		}
		if !isAllDigits(cellphone) || len(cellphone) < 10 || len(cellphone) > 13 {
			s.Renderer.Render(w, r, "complete_profile.html", map[string]any{
				"flash_messages": []web.FlashMessage{{Category: "danger", Message: "Telefone inválido. Digite apenas números."}},
			})
			return
		}

		used, err := s.Repo.IsTaxIDUsedByOther(r.Context(), taxID, user.ID)
		if err != nil {
			http.Error(w, "Erro interno", http.StatusInternalServerError)
			return
		}
		if used {
			s.Renderer.Render(w, r, "complete_profile.html", map[string]any{
				"flash_messages": []web.FlashMessage{{Category: "danger", Message: "Este CPF/CNPJ já está associado a outra conta."}},
			})
			return
		}

		if err := s.Repo.UpdateUserProfile(r.Context(), user.ID, taxID, cellphone); err != nil {
			http.Error(w, "Erro ao atualizar perfil", http.StatusInternalServerError)
			return
		}
		if err := s.Repo.UpdateUserName(r.Context(), user.ID, firstName, lastName); err != nil {
			http.Error(w, "Erro ao atualizar perfil", http.StatusInternalServerError)
			return
		}

		web.AddFlash(w, "success", "Perfil atualizado! Agora você já pode comprar ingressos.", s.Cfg.SessionCookieSecure)
		target := security.SafeRedirectTarget(r.URL.Query().Get("next"), r.Host, "/dashboard")
		http.Redirect(w, r, target, http.StatusFound) //nolint:gosec // sanitized by SafeRedirectTarget
		return
	}

	s.Renderer.Render(w, r, "complete_profile.html", nil)
}

func (s *Server) handleServePersistentFile(w http.ResponseWriter, r *http.Request) {
	filename := strings.TrimPrefix(r.URL.Path, "/persistent/")
	allowedPrefix := s.Cfg.PartyLogosFolder + "/"
	ext := strings.ToLower(filepath.Ext(filename))
	validExt := ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".gif" || ext == ".webp"

	if !strings.HasPrefix(filename, allowedPrefix) ||
		strings.Contains(filename, "..") ||
		strings.ContainsRune(filename, '\\') ||
		strings.ContainsRune(filename, '\x00') ||
		!validExt {
		http.NotFound(w, r)
		return
	}

	data, contentType, err := s.Storage.Get(r.Context(), filename)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.NotFound(w, r)
		return
	}
	if !strings.HasPrefix(strings.ToLower(contentType), "image/") {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("Content-Disposition", "inline")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(data) //nolint:gosec // content type is restricted to image/* above
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}
