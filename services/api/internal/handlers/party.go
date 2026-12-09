package handlers

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/muriloscolari/attendancemanager/api/internal/auth"
	"github.com/muriloscolari/attendancemanager/api/internal/config"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
	"github.com/muriloscolari/attendancemanager/api/internal/repository"
	"github.com/muriloscolari/attendancemanager/api/internal/storage"
	"github.com/muriloscolari/attendancemanager/api/internal/web"
)

func (s *Server) loadAuthorizedParty(w http.ResponseWriter, r *http.Request, api bool) (*models.Party, *models.User, bool) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		if api {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
		} else {
			http.Redirect(w, r, "/auth/login", http.StatusFound)
		}
		return nil, nil, false
	}

	partyID, err := strconv.ParseInt(chi.URLParam(r, "partyID"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return nil, nil, false
	}

	party, err := s.Repo.GetPartyByID(r.Context(), partyID)
	if err != nil {
		http.NotFound(w, r)
		return nil, nil, false
	}

	ok, err := s.Repo.HasPartyAccess(r.Context(), party, user.ID)
	if err != nil {
		http.Error(w, "Erro interno", http.StatusInternalServerError)
		return nil, nil, false
	}
	if !ok {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return nil, nil, false
	}

	return party, user, true
}

func (s *Server) handleCreateParty(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	name := strings.TrimSpace(r.FormValue("party_name"))
	if name == "" || len(name) > 120 {
		web.AddFlash(w, "danger", "O nome da festa não pode ser vazio ou ter mais de 120 caracteres.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}

	party, err := s.Repo.CreateParty(r.Context(), name, user.ID)
	if err != nil {
		http.Error(w, "Erro ao criar festa", http.StatusInternalServerError)
		return
	}
	web.AddFlash(w, "success", fmt.Sprintf(`Festa "%s" criada!`, name), s.Cfg.SessionCookieSecure)
	http.Redirect(w, r, fmt.Sprintf("/party/%d", party.ID), http.StatusFound) //nolint:gosec // party.ID is an integer
}

func (s *Server) handleAddCollaboration(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	shareCode := strings.TrimSpace(r.FormValue("share_code"))
	party, err := s.Repo.GetPartyByShareCode(r.Context(), shareCode)
	if err != nil {
		web.AddFlash(w, "danger", "Código de compartilhamento inválido.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}
	if party.UserID == user.ID {
		web.AddFlash(w, "warning", "Você não pode se adicionar como colaborador da sua própria festa.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}
	added, err := s.Repo.AddCollaborator(r.Context(), party.ID, user.ID)
	if err != nil {
		http.Error(w, "Erro interno", http.StatusInternalServerError)
		return
	}
	if !added {
		web.AddFlash(w, "info", "Você já é um colaborador desta festa.", s.Cfg.SessionCookieSecure)
	} else {
		web.AddFlash(w, "success", fmt.Sprintf(`Você agora é um colaborador da festa "%s"!`, party.Name), s.Cfg.SessionCookieSecure)
	}
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}

func (s *Server) handlePartyManager(w http.ResponseWriter, r *http.Request) {
	party, user, ok := s.loadAuthorizedParty(w, r, false)
	if !ok {
		return
	}
	pm := partyToMap(*party)
	ownerName := ""
	if ownerUser, uErr := s.Repo.GetUserByID(r.Context(), party.UserID); uErr == nil && ownerUser != nil {
		ownerName = ownerUser.DisplayName()
	}
	ownerAcc, err := s.Repo.GetMercadoPagoAccountByUserID(r.Context(), party.UserID)
	ownerHasMP := err == nil && ownerAcc != nil && ownerAcc.IsActive
	mpOwnerLabel := ""
	if ownerHasMP {
		if ownerAcc.MPNickname != nil && *ownerAcc.MPNickname != "" {
			mpOwnerLabel = *ownerAcc.MPNickname
		} else if ownerAcc.MPEmail != nil && *ownerAcc.MPEmail != "" {
			mpOwnerLabel = *ownerAcc.MPEmail
		} else {
			mpOwnerLabel = ownerAcc.MPUserID
		}
	}
	pm["owner"] = map[string]any{
		"username":               ownerName,
		"has_active_mercadopago": ownerHasMP,
	}
	if maxGuests, used, capErr := s.Repo.GuestCapacity(r.Context(), party.ID); capErr == nil {
		pm["guest_count"] = used
		if maxGuests != nil {
			pm["guest_limit"] = *maxGuests
		}
	}
	if party.SalesPausedUntil != nil {
		pm["sales_paused_until_display"] = party.SalesPausedUntil.In(s.BRLoc).Format("02/01/2006 15:04")
	}

	s.Renderer.Render(w, r, "party_manager.html", map[string]any{
		"party":                   pm,
		"is_owner":                party.UserID == user.ID,
		"hide_mobile_scanner":     true,
		"active_payment_provider": s.Cfg.PaymentProvider,
		"mp_configured":           s.MercadoPago != nil && s.MercadoPago.IsOAuthConfigured(),
		"mp_owner_label":          mpOwnerLabel,
		"platform_fee_percent":    s.Cfg.MercadoPagoPlatformFeePercent,
		"pix_fee_percent":         s.Cfg.MercadoPagoPixFeePercent,
	})
}

func (s *Server) handleDeleteParty(w http.ResponseWriter, r *http.Request) {
	party, user, ok := s.loadAuthorizedParty(w, r, false)
	if !ok {
		return
	}
	if party.UserID != user.ID {
		web.AddFlash(w, "danger", "Apenas o dono da festa pode deletá-la.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}

	if party.LogoFilename != nil && *party.LogoFilename != "" {
		_ = s.Storage.Delete(r.Context(), s.Cfg.PartyLogosFolder+"/"+*party.LogoFilename)
	}
	guests, _ := s.Repo.ListAllGuestsForExport(r.Context(), party.ID)
	for _, g := range guests {
		if g.PixQRCodeFilename != nil && *g.PixQRCodeFilename != "" {
			_ = s.Storage.Delete(r.Context(), s.Cfg.PaymentQRCodesFolder+"/"+filepath.Base(*g.PixQRCodeFilename))
		}
	}

	if err := s.Repo.DeleteParty(r.Context(), party.ID); err != nil {
		http.Error(w, "Erro ao deletar festa", http.StatusInternalServerError)
		return
	}
	web.AddFlash(w, "success", fmt.Sprintf(`A festa "%s" foi removida.`, party.Name), s.Cfg.SessionCookieSecure)
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}

func isHEIFBytes(raw []byte) bool {
	if len(raw) < 12 || !bytes.Equal(raw[4:8], []byte("ftyp")) {
		return false
	}
	brand := string(raw[8:12])
	switch brand {
	case "heic", "heix", "hevc", "hevx", "heim", "heis", "hevm", "hevs", "mif1", "msf1", "heif":
		return true
	default:
		return false
	}
}

func (s *Server) processUploadedLogo(ctx context.Context, raw []byte) ([]byte, string, string, error) {
	compressed, outExt, contentType, err := storage.CompressAndValidateImage(raw)
	if err == nil {
		return compressed, outExt, contentType, nil
	}
	if s.Media != nil && isHEIFBytes(raw) {
		converted, convErr := s.Media.ConvertImage(ctx, raw)
		if convErr == nil {
			return storage.CompressAndValidateImage(converted)
		}
	}
	return nil, "", "", err
}

func (s *Server) handleUploadLogo(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadAuthorizedParty(w, r, true)
	if !ok {
		return
	}
	if err := r.ParseMultipartForm(10 << 20); err != nil { //nolint:gosec // limit is bounded to 10 MB
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "Erro ao ler arquivo."})
		return
	}
	file, header, err := r.FormFile("party_logo")
	if err != nil || header.Filename == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "Nenhum arquivo selecionado."})
		return
	}
	defer func() { _ = file.Close() }()
	_ = header

	raw, err := io.ReadAll(io.LimitReader(file, (10<<20)+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "Arquivo inválido."})
		return
	}
	if len(raw) > 10<<20 {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"success": false, "message": "A imagem ultrapassa o limite máximo de 10 MB."})
		return
	}

	compressed, outExt, contentType, err := s.processUploadedLogo(r.Context(), raw)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "Arquivo de imagem inválido ou não suportado (use PNG, JPG, HEIC, WebP, GIF, BMP ou TIFF)."})
		return
	}

	randBytes := make([]byte, 16)
	_, _ = rand.Read(randBytes)
	finalFilename := fmt.Sprintf("%d_%s.%s", party.ID, hex.EncodeToString(randBytes), outExt)
	key := s.Cfg.PartyLogosFolder + "/" + finalFilename

	if err := s.Storage.Upload(r.Context(), key, compressed, contentType); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "Erro ao fazer upload do logo."})
		return
	}

	oldLogo := party.LogoFilename
	if err := s.Repo.UpdatePartyLogo(r.Context(), party.ID, finalFilename); err != nil {
		_ = s.Storage.Delete(r.Context(), key)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "Erro ao salvar logo."})
		return
	}
	if oldLogo != nil && *oldLogo != "" {
		_ = s.Storage.Delete(r.Context(), s.Cfg.PartyLogosFolder+"/"+*oldLogo)
	}

	// Use the same-origin proxy instead of a presigned URL: the client appends
	// a cache-busting query string, which would break a signed URL.
	writeJSON(w, http.StatusOK, map[string]any{
		"success":  true,
		"message":  "Logo da festa atualizado!",
		"logo_url": "/persistent/" + key,
	})
}

func (s *Server) handleUpdatePartyDetails(w http.ResponseWriter, r *http.Request) {
	party, user, ok := s.loadAuthorizedParty(w, r, true)
	if !ok {
		return
	}
	isOwner := user != nil && party.UserID == user.ID

	var data map[string]any
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "Payload inválido."})
		return
	}

	partyName := strings.TrimSpace(fmt.Sprintf("%v", data["party_name"]))
	if data["party_name"] == nil || partyName == "" || len(partyName) > 120 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "O nome da festa não pode ser vazio ou ter mais de 120 caracteres."})
		return
	}

	var publicDesc, location *string
	if v, exists := data["public_description"]; exists && v != nil {
		str := fmt.Sprintf("%v", v)
		if len(str) > 5000 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "Descrição muito longa."})
			return
		}
		publicDesc = &str
	}
	if v, exists := data["location"]; exists && v != nil {
		str := fmt.Sprintf("%v", v)
		if len(str) > 255 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "Local muito longo."})
			return
		}
		location = &str
	}

	// Pricing and public sales are financial controls reserved to the party owner.
	// Collaborators can edit operational details but must not be able to zero the
	// price or enable sales behind the owner's back.
	priceCents := party.TicketPriceCents
	if v, exists := data["ticket_price"]; exists && v != nil {
		if !isOwner {
			writeJSON(w, http.StatusForbidden, map[string]any{"success": false, "message": "Apenas o dono do evento pode alterar o preço do ingresso."})
			return
		}
		priceStr := strings.ReplaceAll(fmt.Sprintf("%v", v), ",", ".")
		priceFloat, err := strconv.ParseFloat(priceStr, 64)
		if err != nil || priceFloat < 0 || priceFloat > 10_000_000 || math.IsNaN(priceFloat) || math.IsInf(priceFloat, 0) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "Preço do ingresso inválido. Use um número (ex: 50.00)."})
			return
		}
		priceCents = int64(math.Round(priceFloat * 100))
	}

	allowPublic := party.AllowPublicPurchase
	if v, exists := data["allow_public_purchase"]; exists {
		if !isOwner {
			writeJSON(w, http.StatusForbidden, map[string]any{"success": false, "message": "Apenas o dono do evento pode habilitar a venda pública."})
			return
		}
		allowPublic, _ = v.(bool)
	}
	if s.Cfg.PaymentProvider == "mercadopago" && priceCents > 0 && allowPublic {
		ownerAcc, err := s.Repo.GetMercadoPagoAccountByUserID(r.Context(), party.UserID)
		if err != nil || ownerAcc == nil || !ownerAcc.IsActive {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"success": false,
				"message": "O dono do evento precisa conectar uma conta do Mercado Pago antes de habilitar a venda pública de ingressos pagos.",
			})
			return
		}
	}

	var eventDate *time.Time
	if v, exists := data["event_date"]; exists && v != nil && fmt.Sprintf("%v", v) != "" {
		parsed, err := time.Parse("2006-01-02", fmt.Sprintf("%v", v))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "Formato de data inválido. Use AAAA-MM-DD."})
			return
		}
		eventDate = &parsed
	}

	var eventTime *string
	if v, exists := data["event_time"]; exists && v != nil && fmt.Sprintf("%v", v) != "" {
		str := fmt.Sprintf("%v", v)
		if _, err := time.Parse("15:04", str); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "Formato de hora inválido. Use HH:MM."})
			return
		}
		eventTime = &str
	}

	var maxGuests *int
	if v, exists := data["max_guests"]; exists && v != nil && strings.TrimSpace(fmt.Sprintf("%v", v)) != "" {
		n, err := strconv.Atoi(strings.TrimSpace(fmt.Sprintf("%v", v)))
		if err != nil || n < 0 || n > 1000000 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "Limite de convidados inválido."})
			return
		}
		maxGuests = &n
	}

	if err := s.Repo.UpdatePartyDetails(r.Context(), party.ID, partyName, publicDesc, location, priceCents, allowPublic, eventDate, eventTime, maxGuests); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "Erro ao atualizar festa."})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    "Informações da festa atualizadas!",
		"party_name": partyName,
	})
}

func (s *Server) handleToggleGuestCount(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadAuthorizedParty(w, r, true)
	if !ok {
		return
	}
	val, err := s.Repo.ToggleGuestCount(r.Context(), party.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":          true,
		"message":          "Visibilidade da contagem de convidados atualizada.",
		"show_guest_count": val,
	})
}

func (s *Server) loadPartyLogoBytes(ctx context.Context, party *models.Party) []byte {
	if party.LogoFilename == nil || *party.LogoFilename == "" {
		return nil
	}
	data, _, err := s.Storage.Get(ctx, s.Cfg.PartyLogosFolder+"/"+*party.LogoFilename)
	if err != nil {
		return nil
	}
	return data
}

func qrInviteCacheKey(guest models.Guest, party models.Party) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		guest.QRHash,
		guest.Name,
		party.Name,
		party.InviteFont,
		derefString(party.LogoFilename),
		derefString(guest.TicketTierName),
	}, "\x00")))
	return "invite_qr_cache/" + hex.EncodeToString(sum[:])
}

func (s *Server) handleServeQRCode(w http.ResponseWriter, r *http.Request) {
	qrHash := chi.URLParam(r, "qrHash")
	guest, err := s.Repo.GetGuestByQRHash(r.Context(), qrHash)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	party, err := s.Repo.GetPartyByID(r.Context(), guest.PartyID)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	if guest.PaymentStatus == "paid" || guest.PaymentStatus == "not_applicable" {
		cacheKey := qrInviteCacheKey(*guest, *party)
		if cached, _, ok := s.Storage.CacheGet(cacheKey); ok {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(cached) //nolint:gosec // generated PNG
			return
		}
		logoBytes := s.loadPartyLogoBytes(r.Context(), party)
		pngBytes, err := s.Media.RenderInviteWithTier(r.Context(), guest.QRHash, guest.Name, party.Name, party.InviteFont, derefString(guest.TicketTierName), logoBytes)
		if err != nil {
			http.Error(w, "Falha ao gerar a imagem do QR Code.", http.StatusInternalServerError)
			return
		}
		s.Storage.CacheSet(cacheKey, pngBytes, "image/png")
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes) //nolint:gosec // generated PNG
		return
	}

	web.AddFlash(w, "warning", "O ingresso ainda não foi pago.", s.Cfg.SessionCookieSecure)
	paymentIdent := ""
	if guest.PaymentToken != nil && *guest.PaymentToken != "" {
		paymentIdent = *guest.PaymentToken
	} else if guest.PaymentProvider == "abacatepay" && guest.PaymentChargeID != nil && *guest.PaymentChargeID != "" {
		paymentIdent = *guest.PaymentChargeID
	}
	if paymentIdent != "" && guest.PaymentChargeID != nil && *guest.PaymentChargeID != "" {
		http.Redirect(w, r, "/show_ticket_payment/"+paymentIdent, http.StatusFound) //nolint:gosec // fixed local prefix
		return
	}
	if guest.PurchaseLinkID != nil && *guest.PurchaseLinkID != "" {
		http.Redirect(w, r, "/buy_ticket/owner_invite/"+*guest.PurchaseLinkID, http.StatusFound) //nolint:gosec // fixed local prefix
		return
	}
	http.Error(w, "Ingresso não disponível.", http.StatusForbidden)
}

func (s *Server) handlePreviewInvite(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadAuthorizedParty(w, r, true)
	if !ok {
		return
	}
	fontName := r.URL.Query().Get("font_name")
	if !config.AllowedInviteFonts[fontName] {
		if config.AllowedInviteFonts[party.InviteFont] {
			fontName = party.InviteFont
		} else {
			fontName = "Montserrat-Regular"
		}
	}
	logoBytes := s.loadPartyLogoBytes(r.Context(), party)
	pngBytes, err := s.Media.RenderInvite(r.Context(), "PREVIEW_QR_HASH", "Nome do Convidado Teste", party.Name, fontName, logoBytes)
	if err != nil {
		http.Error(w, "Falha ao gerar pré-visualização.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(pngBytes) //nolint:gosec // generated PNG
}

func (s *Server) handleGetStats(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadAuthorizedParty(w, r, true)
	if !ok {
		return
	}
	stats, err := s.Repo.GetPartyStats(r.Context(), party.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao carregar estatísticas"})
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleFontSelection(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadAuthorizedParty(w, r, true)
	if !ok {
		return
	}
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]string{"selected_font": party.InviteFont})
		return
	}
	var body struct {
		FontName string `json:"font_name"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.FontName == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "Nome da fonte não fornecido."})
		return
	}
	if !config.AllowedInviteFonts[body.FontName] {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "Fonte selecionada inválida."})
		return
	}
	if err := s.Repo.UpdatePartyFont(r.Context(), party.ID, body.FontName); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "Erro ao salvar fonte."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"message":       "Fonte do convite atualizada com sucesso!",
		"selected_font": body.FontName,
	})
}

func (s *Server) handleSalesPause(w http.ResponseWriter, r *http.Request) {
	party, user, ok := s.loadAuthorizedParty(w, r, true)
	if !ok {
		return
	}
	if party.UserID != user.ID {
		writeJSON(w, http.StatusForbidden, map[string]any{"success": false, "message": "Apenas o dono do evento pode pausar as vendas."})
		return
	}

	var body struct {
		Action        string `json:"action"`
		DurationHours *int   `json:"duration_hours"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "Payload inválido."})
		return
	}

	if body.Action == "resume" {
		if err := s.Repo.UpdateSalesPause(r.Context(), party.ID, false, nil); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "Erro ao retomar as vendas."})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"success":            true,
			"message":            "Vendas retomadas.",
			"sales_paused":       false,
			"sales_paused_until": nil,
		})
		return
	}

	if body.Action != "pause" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "Ação inválida."})
		return
	}

	var until *time.Time
	if body.DurationHours != nil && *body.DurationHours > 0 {
		if *body.DurationHours > 8760 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "A pausa pode durar no máximo 365 dias."})
			return
		}
		t := time.Now().Add(time.Duration(*body.DurationHours) * time.Hour)
		until = &t
	}
	if err := s.Repo.UpdateSalesPause(r.Context(), party.ID, true, until); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "Erro ao pausar as vendas."})
		return
	}
	untilISO := ""
	if until != nil {
		untilISO = until.In(s.BRLoc).Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":            true,
		"message":            "Vendas pausadas.",
		"sales_paused":       true,
		"sales_paused_until": untilISO,
	})
}

func (s *Server) handleGuests(w http.ResponseWriter, r *http.Request) {
	party, user, ok := s.loadAuthorizedParty(w, r, true)
	if !ok {
		return
	}
	if r.Method == http.MethodPost {
		var body struct {
			Name string `json:"name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		name := strings.TrimSpace(body.Name)
		if name == "" || len(name) > 100 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "O nome do convidado é obrigatório e deve ter até 100 caracteres."})
			return
		}
		g, err := s.Repo.CreateFreeGuestWithCapacity(r.Context(), party.ID, user.ID, name, nil, "not_applicable", 0)
		if errors.Is(err, repository.ErrCapacityExceeded) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "O limite de convidados deste evento foi atingido."})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao criar convidado."})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"id":             g.ID,
			"name":           g.Name,
			"qr_hash":        g.QRHash,
			"entered":        g.Entered,
			"qr_image_url":   fmt.Sprintf("/party/qr/%s.png", g.QRHash),
			"check_in_time":  g.CheckInTimeStr(s.BRLoc),
			"added_by":       g.AddedByUsername,
			"payment_status": g.PaymentStatus,
		})
		return
	}

	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	if perPage < 1 {
		perPage = 50
	}
	if perPage > 100 {
		perPage = 100
	}
	search := r.URL.Query().Get("search")
	sortBy := r.URL.Query().Get("sort_by")
	if sortBy == "" {
		sortBy = "name"
	}
	sortDir := r.URL.Query().Get("sort_dir")
	if sortDir == "" {
		sortDir = "asc"
	}

	gp, err := s.Repo.ListGuestsPaginated(r.Context(), party.ID, page, perPage, search, sortBy, sortDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao listar convidados."})
		return
	}

	items := make([]map[string]any, 0, len(gp.Guests))
	for _, g := range gp.Guests {
		items = append(items, map[string]any{
			"id":               g.ID,
			"name":             g.Name,
			"qr_hash":          g.QRHash,
			"entered":          g.Entered,
			"qr_image_url":     fmt.Sprintf("/party/qr/%s.png", g.QRHash),
			"check_in_time":    g.CheckInTimeStr(s.BRLoc),
			"added_by":         g.AddedByUsername,
			"payment_status":   g.PaymentStatus,
			"purchased_by":     g.PurchasedByUsername,
			"purchase_link_id": g.PurchaseLinkID,
			"purchase_price":   g.PurchasePriceFloat(),
			"ticket_tier_name": derefString(g.TicketTierName),
		})
	}
	totalPages := int((gp.TotalItems + int64(perPage) - 1) / int64(perPage))
	writeJSON(w, http.StatusOK, map[string]any{
		"guests": items,
		"pagination": map[string]any{
			"page":        page,
			"per_page":    perPage,
			"total_pages": totalPages,
			"total_items": gp.TotalItems,
			"has_next":    page < totalPages,
			"has_prev":    page > 1,
		},
	})
}

func (s *Server) handleMarkEntered(w http.ResponseWriter, r *http.Request) {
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

	authorized := false
	if user := auth.UserFromContext(r.Context()); user != nil {
		authorized, _ = s.Repo.HasPartyAccess(r.Context(), party, user.ID)
	}
	if !authorized {
		if c, err := r.Cookie("party_code"); err == nil && c.Value != "" {
			authorized = subtle.ConstantTimeCompare([]byte(strings.ToUpper(c.Value)), []byte(party.PartyCode)) == 1
		}
	}
	if !authorized {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Não autorizado a validar ingressos desta festa."})
		return
	}

	qrHash := chi.URLParam(r, "qrHash")
	outcome, err := s.Repo.AtomicCheckIn(r.Context(), partyID, qrHash, party.TicketPriceCents)
	if errors.Is(err, repository.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "QR Code inválido para esta festa"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao registrar entrada"})
		return
	}

	g := outcome.Guest
	if outcome.Unpaid {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"id":            g.ID,
			"name":          g.Name,
			"qr_hash":       g.QRHash,
			"entered":       false,
			"message":       fmt.Sprintf("Ingresso de %s não foi pago (Status: %s).", g.Name, g.PaymentStatus),
			"is_new_entry":  false,
			"check_in_time": g.CheckInTimeStr(s.BRLoc),
			"error_type":    "payment_pending",
		})
		return
	}

	if !outcome.IsNewEntry {
		writeJSON(w, http.StatusOK, map[string]any{
			"id":               g.ID,
			"name":             g.Name,
			"qr_hash":          g.QRHash,
			"entered":          true,
			"message":          fmt.Sprintf("%s já entrou às %s.", g.Name, g.CheckInTimeStr(s.BRLoc)),
			"is_new_entry":     false,
			"check_in_time":    g.CheckInTimeStr(s.BRLoc),
			"ticket_tier_name": derefString(g.TicketTierName),
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"id":               g.ID,
		"name":             g.Name,
		"qr_hash":          g.QRHash,
		"entered":          true,
		"message":          fmt.Sprintf("Entrada liberada! Bem-vindo(a), %s!", g.Name),
		"is_new_entry":     true,
		"check_in_time":    g.CheckInTimeStr(s.BRLoc),
		"ticket_tier_name": derefString(g.TicketTierName),
	})
}

func (s *Server) handleCheckinData(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadAuthorizedParty(w, r, true)
	if !ok {
		return
	}
	timestamps, err := s.Repo.ListCheckInTimestamps(r.Context(), party.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro interno"})
		return
	}
	out := make([]string, 0, len(timestamps))
	for _, ts := range timestamps {
		out = append(out, ts.In(s.BRLoc).Format(time.RFC3339))
	}
	writeJSON(w, http.StatusOK, map[string]any{"check_ins": out})
}

func (s *Server) handleEditGuestName(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadAuthorizedParty(w, r, true)
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	newName := strings.TrimSpace(body.Name)
	if newName == "" || len(newName) > 100 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Nome do convidado inválido."})
		return
	}
	g, err := s.Repo.UpdateGuestName(r.Context(), party.ID, chi.URLParam(r, "qrHash"), newName)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro interno"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":            g.ID,
		"name":          g.Name,
		"qr_hash":       g.QRHash,
		"entered":       g.Entered,
		"qr_image_url":  fmt.Sprintf("/party/qr/%s.png", g.QRHash),
		"check_in_time": g.CheckInTimeStr(s.BRLoc),
		"message":       "Nome do convidado atualizado.",
	})
}

func (s *Server) handleToggleEntryManually(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadAuthorizedParty(w, r, true)
	if !ok {
		return
	}
	qrHash := chi.URLParam(r, "qrHash")
	existing, err := s.Repo.GetGuestByQRHashAndParty(r.Context(), party.ID, qrHash)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro interno"})
		return
	}
	isPaidTicket := party.TicketPriceCents > 0 || (existing.PurchasePriceCents != nil && *existing.PurchasePriceCents > 0)
	if !existing.Entered && existing.PaymentStatus != "paid" && existing.PaymentStatus != "not_applicable" && isPaidTicket {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Ingresso ainda não foi pago."})
		return
	}
	g, err := s.Repo.ToggleEntryManually(r.Context(), party.ID, qrHash)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro interno"})
		return
	}
	action := "marcado(a) como AUSENTE"
	if g.Entered {
		action = "marcado(a) como PRESENTE"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":            g.ID,
		"name":          g.Name,
		"qr_hash":       g.QRHash,
		"entered":       g.Entered,
		"message":       fmt.Sprintf("Status de %s alterado: %s.", g.Name, action),
		"check_in_time": g.CheckInTimeStr(s.BRLoc),
	})
}

func (s *Server) handleDeleteGuest(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadAuthorizedParty(w, r, true)
	if !ok {
		return
	}
	g, err := s.Repo.DeleteGuest(r.Context(), party.ID, chi.URLParam(r, "qrHash"))
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro interno"})
		return
	}
	if g.PixQRCodeFilename != nil && *g.PixQRCodeFilename != "" {
		_ = s.Storage.Delete(r.Context(), s.Cfg.PaymentQRCodesFolder+"/"+filepath.Base(*g.PixQRCodeFilename))
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": fmt.Sprintf("Convidado %s removido com sucesso.", g.Name)})
}

func SanitizeCSVCell(value string) string {
	if value == "" {
		return ""
	}
	switch value[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + value
	default:
		return value
	}
}

func (s *Server) handleExportCSV(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadAuthorizedParty(w, r, true)
	if !ok {
		return
	}
	guests, err := s.Repo.ListAllGuestsForExport(r.Context(), party.ID)
	if err != nil {
		http.Error(w, "Erro ao exportar CSV", http.StatusInternalServerError)
		return
	}

	paymentLabels := map[string]string{
		"not_applicable":       "Gratuito",
		"pending_owner_invite": "Aguardando Pagamento (Dono)",
		"pending":              "Aguardando Pagamento",
		"paid":                 "Pago",
		"failed":               "Pagamento Falhou",
		"refunded":             "Estornado",
	}

	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	_ = cw.Write([]string{"Nome", "Lote", "Status Entrada", "Data Check-in", "Status Pagamento", "Preço Pago", "Comprado Por", "Adicionado Por"})

	for _, g := range guests {
		statusDisplay := paymentLabels[g.PaymentStatus]
		if statusDisplay == "" {
			statusDisplay = g.PaymentStatus
		}
		priceExport := "N/A"
		if pf := g.PurchasePriceFloat(); pf != nil {
			priceExport = strings.ReplaceAll(fmt.Sprintf("%.2f", *pf), ".", ",")
		}
		purchasedBy := "N/A"
		if g.PurchasedByUsername != nil && *g.PurchasedByUsername != "" {
			purchasedBy = *g.PurchasedByUsername
		}
		addedBy := g.AddedByUsername
		if addedBy == "" {
			addedBy = "N/A"
		}
		enteredStr := "Não"
		if g.Entered {
			enteredStr = "Sim"
		}
		tierName := derefString(g.TicketTierName)
		if tierName == "" {
			tierName = "-"
		}
		row := []string{
			SanitizeCSVCell(g.Name),
			SanitizeCSVCell(tierName),
			SanitizeCSVCell(enteredStr),
			SanitizeCSVCell(g.CheckInTimeStr(s.BRLoc)),
			SanitizeCSVCell(statusDisplay),
			SanitizeCSVCell(priceExport),
			SanitizeCSVCell(purchasedBy),
			SanitizeCSVCell(addedBy),
		}
		_ = cw.Write(row)
	}
	cw.Flush()

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=lista_evento_%d.csv", party.ID))
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) handleExportPDF(w http.ResponseWriter, r *http.Request) {
	party, _, ok := s.loadAuthorizedParty(w, r, true)
	if !ok {
		return
	}
	guests, err := s.Repo.ListAllGuestsForExport(r.Context(), party.ID)
	if err != nil {
		http.Error(w, "Erro ao carregar convidados", http.StatusInternalServerError)
		return
	}
	stats, err := s.Repo.GetPartyStats(r.Context(), party.ID)
	if err != nil {
		http.Error(w, "Erro ao carregar estatísticas", http.StatusInternalServerError)
		return
	}

	pdfBytes, err := s.Media.RenderPDF(r.Context(), party.Name, stats, guests, s.BRLoc)
	if err != nil {
		http.Error(w, "Erro ao gerar PDF", http.StatusInternalServerError)
		return
	}

	ts := time.Now().In(s.BRLoc).Format("20060102_150405")
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=relatorio_%d_%s.pdf", party.ID, ts))
	_, _ = w.Write(pdfBytes)
}
