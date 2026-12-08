package handlers

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
	"github.com/muriloscolari/attendancemanager/api/internal/repository"
)

type tierInput struct {
	Name                 string  `json:"name"`
	Description          *string `json:"description"`
	PriceCents           *int64  `json:"price_cents"`
	PriceBRL             string  `json:"price_brl"`
	MaxQuantity          *int    `json:"max_quantity"`
	StartsAt             *string `json:"starts_at"`
	EndsAt               *string `json:"ends_at"`
	ActivatesAfterTierID *int64  `json:"activates_after_tier_id"`
	SortOrder            int     `json:"sort_order"`
	IsActive             *bool   `json:"is_active"`
}

func parseOptionalDateTime(raw *string, loc *time.Location) (*time.Time, error) {
	if raw == nil {
		return nil, nil
	}
	s := strings.TrimSpace(*raw)
	if s == "" {
		return nil, nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			u := t.UTC()
			return &u, nil
		}
	}
	return nil, errors.New("formato de data inválido")
}

func parsePriceCentsInput(cents *int64, brl string) (int64, error) {
	if cents != nil {
		if *cents < 0 {
			return 0, errors.New("o preço não pode ser negativo")
		}
		return *cents, nil
	}
	clean := strings.TrimSpace(strings.ReplaceAll(brl, "R$", ""))
	if clean == "" {
		return 0, nil
	}
	// Handle both "1.234,56" and "50.00"
	if strings.Contains(clean, ",") {
		clean = strings.ReplaceAll(clean, ".", "")
		clean = strings.ReplaceAll(clean, ",", ".")
	}
	val, err := strconv.ParseFloat(clean, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 || val > 10_000_000 {
		return 0, errors.New("preço inválido")
	}
	return int64(math.Round(val * 100)), nil
}

func (s *Server) buildTierFromInput(partyID int64, in tierInput) (models.TicketTier, string) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 120 {
		return models.TicketTier{}, "Informe o nome do lote/tipo (até 120 caracteres)."
	}
	var desc *string
	if in.Description != nil {
		d := strings.TrimSpace(*in.Description)
		if len(d) > 255 {
			return models.TicketTier{}, "A descrição do lote deve ter até 255 caracteres."
		}
		if d != "" {
			desc = &d
		}
	}
	priceCents, err := parsePriceCentsInput(in.PriceCents, in.PriceBRL)
	if err != nil {
		return models.TicketTier{}, err.Error()
	}
	if in.MaxQuantity != nil && *in.MaxQuantity <= 0 {
		return models.TicketTier{}, "O estoque máximo do lote deve ser maior que zero."
	}
	startsAt, err := parseOptionalDateTime(in.StartsAt, s.BRLoc)
	if err != nil {
		return models.TicketTier{}, "Data de início inválida."
	}
	endsAt, err := parseOptionalDateTime(in.EndsAt, s.BRLoc)
	if err != nil {
		return models.TicketTier{}, "Data de término inválida."
	}
	if startsAt != nil && endsAt != nil && !endsAt.After(*startsAt) {
		return models.TicketTier{}, "A data de término deve ser posterior à data de início."
	}
	isActive := true
	if in.IsActive != nil {
		isActive = *in.IsActive
	}
	var prevID *int64
	if in.ActivatesAfterTierID != nil && *in.ActivatesAfterTierID > 0 {
		prevID = in.ActivatesAfterTierID
	}
	return models.TicketTier{
		PartyID:              partyID,
		Name:                 name,
		Description:          desc,
		PriceCents:           priceCents,
		MaxQuantity:          in.MaxQuantity,
		StartsAt:             startsAt,
		EndsAt:               endsAt,
		ActivatesAfterTierID: prevID,
		SortOrder:            in.SortOrder,
		IsActive:             isActive,
	}, ""
}

func (s *Server) loadOwnedParty(w http.ResponseWriter, r *http.Request) (*models.Party, *models.User, bool) {
	party, user, ok := s.loadAuthorizedParty(w, r, true)
	if !ok {
		return nil, nil, false
	}
	if user == nil || party.UserID != user.ID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Apenas o dono do evento pode gerenciar lotes e cupons."})
		return nil, nil, false
	}
	return party, user, true
}

func (s *Server) handleListTiers(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadOwnedParty(w, r)
	if !ok {
		return
	}
	tiers, err := s.Repo.ListTicketTiersWithStatus(r.Context(), party.ID, time.Now().UTC())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao listar lotes."})
		return
	}
	if tiers == nil {
		tiers = []models.TicketTierStatus{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tiers": tiers})
}

func (s *Server) handleCreateTier(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadOwnedParty(w, r)
	if !ok {
		return
	}
	var in tierInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "JSON inválido."})
		return
	}
	tier, msg := s.buildTierFromInput(party.ID, in)
	if msg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
		return
	}
	created, err := s.Repo.CreateTicketTier(r.Context(), tier)
	if errors.Is(err, repository.ErrNotFound) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Lote anterior não encontrado."})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao criar lote."})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"tier": created})
}

func (s *Server) handleUpdateTier(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadOwnedParty(w, r)
	if !ok {
		return
	}
	tierID, err := strconv.ParseInt(chi.URLParam(r, "tierID"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	var in tierInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "JSON inválido."})
		return
	}
	tier, msg := s.buildTierFromInput(party.ID, in)
	if msg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
		return
	}
	tier.ID = tierID
	updated, err := s.Repo.UpdateTicketTier(r.Context(), tier)
	if errors.Is(err, repository.ErrTierCycle) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Não é possível criar um ciclo entre lotes encadeados."})
		return
	}
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao atualizar lote."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tier": updated})
}

func (s *Server) handleDeleteTier(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadOwnedParty(w, r)
	if !ok {
		return
	}
	tierID, err := strconv.ParseInt(chi.URLParam(r, "tierID"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	deleted, err := s.Repo.DeleteTicketTier(r.Context(), party.ID, tierID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao excluir lote."})
		return
	}
	if !deleted {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

type couponInput struct {
	Code          string  `json:"code"`
	PromoterName  *string `json:"promoter_name"`
	DiscountType  string  `json:"discount_type"`
	DiscountValue int64   `json:"discount_value"`
	MaxUses       *int    `json:"max_uses"`
	StartsAt      *string `json:"starts_at"`
	EndsAt        *string `json:"ends_at"`
	IsActive      *bool   `json:"is_active"`
	TierIDs       []int64 `json:"tier_ids"`
}

func (s *Server) buildCouponFromInput(partyID int64, in couponInput) (models.PromoCoupon, string) {
	code := repository.NormalizeCouponCode(in.Code)
	if code == "" || len(code) > 40 {
		return models.PromoCoupon{}, "Informe um código válido (até 40 caracteres)."
	}
	var promoter *string
	if in.PromoterName != nil {
		p := strings.TrimSpace(*in.PromoterName)
		if len(p) > 100 {
			return models.PromoCoupon{}, "Nome do promoter deve ter até 100 caracteres."
		}
		if p != "" {
			promoter = &p
		}
	}
	dt := strings.TrimSpace(in.DiscountType)
	if dt == "" {
		dt = models.DiscountNone
	}
	val := in.DiscountValue
	switch dt {
	case models.DiscountNone:
		val = 0
	case models.DiscountPercent:
		if val <= 0 || val > 100 {
			return models.PromoCoupon{}, "Desconto percentual deve estar entre 1% e 100%."
		}
	case models.DiscountFixedCents:
		if val <= 0 {
			return models.PromoCoupon{}, "Desconto fixo deve ser maior que zero."
		}
	default:
		return models.PromoCoupon{}, "Tipo de desconto inválido."
	}
	if in.MaxUses != nil && *in.MaxUses <= 0 {
		return models.PromoCoupon{}, "O limite de usos deve ser maior que zero."
	}
	startsAt, err := parseOptionalDateTime(in.StartsAt, s.BRLoc)
	if err != nil {
		return models.PromoCoupon{}, "Data de início inválida."
	}
	endsAt, err := parseOptionalDateTime(in.EndsAt, s.BRLoc)
	if err != nil {
		return models.PromoCoupon{}, "Data de término inválida."
	}
	if startsAt != nil && endsAt != nil && !endsAt.After(*startsAt) {
		return models.PromoCoupon{}, "A data de término deve ser posterior à data de início."
	}
	isActive := true
	if in.IsActive != nil {
		isActive = *in.IsActive
	}
	return models.PromoCoupon{
		PartyID:      partyID,
		Code:         code,
		PromoterName: promoter,
		DiscountType: dt,
		DiscountVal:  val,
		MaxUses:      in.MaxUses,
		StartsAt:     startsAt,
		EndsAt:       endsAt,
		IsActive:     isActive,
		TierIDs:      in.TierIDs,
	}, ""
}

func (s *Server) handleListCoupons(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadOwnedParty(w, r)
	if !ok {
		return
	}
	coupons, err := s.Repo.ListPromoCouponsByParty(r.Context(), party.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao listar cupons."})
		return
	}
	if coupons == nil {
		coupons = []models.PromoCoupon{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"coupons": coupons})
}

func (s *Server) handleCreateCoupon(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadOwnedParty(w, r)
	if !ok {
		return
	}
	var in couponInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "JSON inválido."})
		return
	}
	c, msg := s.buildCouponFromInput(party.ID, in)
	if msg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
		return
	}
	created, err := s.Repo.CreatePromoCoupon(r.Context(), c)
	if err != nil {
		if strings.Contains(err.Error(), "idx_promo_coupon_party_code") {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Já existe um cupom com este código neste evento."})
			return
		}
		if errors.Is(err, repository.ErrNotFound) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Lote selecionado não pertence a este evento."})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao criar cupom."})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"coupon": created})
}

func (s *Server) handleUpdateCoupon(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadOwnedParty(w, r)
	if !ok {
		return
	}
	couponID, err := strconv.ParseInt(chi.URLParam(r, "couponID"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	var in couponInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "JSON inválido."})
		return
	}
	c, msg := s.buildCouponFromInput(party.ID, in)
	if msg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
		return
	}
	c.ID = couponID
	updated, err := s.Repo.UpdatePromoCoupon(r.Context(), c)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		if strings.Contains(err.Error(), "idx_promo_coupon_party_code") {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Já existe um cupom com este código neste evento."})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao atualizar cupom."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"coupon": updated})
}

func (s *Server) handleDeleteCoupon(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadOwnedParty(w, r)
	if !ok {
		return
	}
	couponID, err := strconv.ParseInt(chi.URLParam(r, "couponID"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	deleted, err := s.Repo.DeletePromoCoupon(r.Context(), party.ID, couponID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao excluir cupom."})
		return
	}
	if !deleted {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) handleCouponStats(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadOwnedParty(w, r)
	if !ok {
		return
	}
	stats, err := s.Repo.ListCouponStatsByParty(r.Context(), party.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao carregar estatísticas."})
		return
	}
	if stats == nil {
		stats = []models.CouponStats{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"stats": stats})
}
