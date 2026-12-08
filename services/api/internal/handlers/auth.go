package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/muriloscolari/attendancemanager/api/internal/auth"
	"github.com/muriloscolari/attendancemanager/api/internal/repository"
	"github.com/muriloscolari/attendancemanager/api/internal/security"
	"github.com/muriloscolari/attendancemanager/api/internal/web"
)

func (s *Server) persistRefreshSession(ctx context.Context, userID int64, pair auth.TokenPair) {
	if pair.RefreshJTI == "" {
		return
	}
	if err := s.Repo.CreateRefreshSession(ctx, userID, pair.RefreshJTI, time.Now().Add(auth.RefreshTokenTTL)); err != nil {
		slog.Error("failed to persist refresh session", "err", err, "user_id", userID)
	}
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if auth.UserFromContext(r.Context()) != nil {
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}

	nextPage := r.URL.Query().Get("next")
	if r.Method == http.MethodPost {
		if !s.verifyTurnstile(r) {
			s.Renderer.Render(w, r, "login.html", map[string]any{
				"flash_messages": []web.FlashMessage{{Category: "danger", Message: "Falha na verificação anti-bot. Tente novamente."}},
			})
			return
		}
		email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
		password := r.FormValue("password")

		user, err := s.Repo.GetUserByEmail(r.Context(), email)
		if err == nil && password != "" && auth.VerifyPassword(password, user.PasswordHash) {
			pair, err := auth.GenerateTokenPair(s.Cfg.SecretKey, user.ID, user.DisplayName(), user.TokenVersion)
			if err != nil {
				http.Error(w, "Internal server error", http.StatusInternalServerError)
				return
			}
			s.persistRefreshSession(r.Context(), user.ID, pair)
			auth.SetAuthCookies(w, pair, s.Cfg.SessionCookieSecure)
			target := security.SafeRedirectTarget(nextPage, r.Host, "/dashboard")
			http.Redirect(w, r, target, http.StatusFound) //nolint:gosec // target is sanitized by SafeRedirectTarget
			return
		}
		s.Renderer.Render(w, r, "login.html", map[string]any{
			"flash_messages": []web.FlashMessage{{Category: "danger", Message: "Email ou senha inválidos."}},
		})
		return
	}

	s.Renderer.Render(w, r, "login.html", nil)
}

func (s *Server) handleSignup(w http.ResponseWriter, r *http.Request) {
	if auth.UserFromContext(r.Context()) != nil {
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}

	nextPage := r.URL.Query().Get("next")
	if r.Method == http.MethodPost {
		firstName := strings.TrimSpace(r.FormValue("first_name"))
		lastName := strings.TrimSpace(r.FormValue("last_name"))
		legacyName := firstName == "" && lastName == ""
		// Legacy clients may still submit a single username field.
		if legacyName {
			firstName, lastName = splitLegacyName(r.FormValue("username"))
		}
		email := normalizeEmail(r.FormValue("email"))
		password := r.FormValue("password")
		confirmPassword := r.FormValue("confirm_password")
		hasConfirmField := r.Form.Has("confirm_password")

		renderError := func(message string) {
			s.Renderer.Render(w, r, "signup.html", map[string]any{
				"first_name":     firstName,
				"last_name":      lastName,
				"email":          email,
				"flash_messages": []web.FlashMessage{{Category: "danger", Message: message}},
			})
		}

		if !s.verifyTurnstile(r) {
			renderError("Falha na verificação anti-bot. Tente novamente.")
			return
		}

		if firstName == "" {
			renderError("Informe seu nome e sobrenome.")
			return
		}
		if lastName == "" && !legacyName {
			renderError("Informe seu nome e sobrenome.")
			return
		}
		if len(firstName) > 80 || len(lastName) > 80 {
			renderError("Nome ou sobrenome muito longo.")
			return
		}
		if !isValidEmail(email) || len(email) > 120 {
			renderError("Informe um e-mail válido.")
			return
		}
		if hasConfirmField && password != confirmPassword {
			renderError("As senhas não coincidem.")
			return
		}
		if msg := auth.ValidatePassword(password); msg != "" {
			renderError(msg)
			return
		}

		if _, err := s.Repo.GetUserByEmail(r.Context(), email); !errors.Is(err, repository.ErrNotFound) {
			renderError("Este email já está em uso.")
			return
		}

		hash, err := auth.HashPassword(password)
		if err != nil {
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}

		if s.Mailer != nil && s.Mailer.Enabled() {
			code, genErr := repository.GenerateSixDigitCode()
			if genErr != nil {
				http.Error(w, "Erro ao gerar código de verificação", http.StatusInternalServerError)
				return
			}
			nonce, nonceErr := generatePendingNonce()
			if nonceErr != nil {
				http.Error(w, "Erro ao iniciar verificação", http.StatusInternalServerError)
				return
			}
			payloadBytes, _ := json.Marshal(pendingSignupPayload{
				FirstName:    firstName,
				LastName:     lastName,
				PasswordHash: hash,
				NextPage:     nextPage,
				Nonce:        nonce,
			})
			if err := s.Repo.CreateEmailCode(r.Context(), email, "signup", code, string(payloadBytes), emailCodeTTL); err != nil {
				http.Error(w, "Erro ao iniciar verificação", http.StatusInternalServerError)
				return
			}
			if err := s.sendAuthCodeEmail(r.Context(), email, "signup", code); err != nil {
				slog.Warn("signup verification email failed", "err", err)
				renderError("Não foi possível enviar o código para este e-mail. Tente novamente.")
				return
			}
			s.setPendingAuthCookie(w, email, "signup", nonce)
			web.AddFlash(w, "info", "Enviamos um código de 6 dígitos para "+email+".", s.Cfg.SessionCookieSecure)
			http.Redirect(w, r, "/auth/verify_email", http.StatusFound)
			return
		}

		user, err := s.Repo.CreateUser(r.Context(), firstName, lastName, email, hash)
		if err != nil {
			http.Error(w, "Erro ao criar usuário", http.StatusInternalServerError)
			return
		}

		pair, err := auth.GenerateTokenPair(s.Cfg.SecretKey, user.ID, user.DisplayName(), user.TokenVersion)
		if err != nil {
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		s.persistRefreshSession(r.Context(), user.ID, pair)
		auth.SetAuthCookies(w, pair, s.Cfg.SessionCookieSecure)
		web.AddFlash(w, "success", "Conta criada com sucesso!", s.Cfg.SessionCookieSecure)
		target := security.SafeRedirectTarget(nextPage, r.Host, "/dashboard")
		http.Redirect(w, r, target, http.StatusFound) //nolint:gosec // sanitized by SafeRedirectTarget
		return
	}

	s.Renderer.Render(w, r, "signup.html", nil)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.RefreshCookieName); err == nil && c.Value != "" {
		if claims, err := auth.ParseToken(s.Cfg.SecretKey, c.Value, "refresh"); err == nil {
			if err := s.Repo.RevokeRefreshSession(r.Context(), claims.UserID, claims.ID); err != nil {
				slog.Error("failed to revoke refresh session", "err", err, "user_id", claims.UserID)
			}
		}
	}
	auth.ClearAuthCookies(w, s.Cfg.SessionCookieSecure)
	http.Redirect(w, r, "/", http.StatusFound)
}

// --- Mobile / JSON API v1 ---

func (s *Server) handleAPILogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Payload inválido"})
		return
	}
	email := strings.ToLower(strings.TrimSpace(body.Email))
	user, err := s.Repo.GetUserByEmail(r.Context(), email)
	if err != nil || body.Password == "" || !auth.VerifyPassword(body.Password, user.PasswordHash) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Email ou senha inválidos"})
		return
	}
	pair, err := auth.GenerateTokenPair(s.Cfg.SecretKey, user.ID, user.DisplayName(), user.TokenVersion)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro interno"})
		return
	}
	s.persistRefreshSession(r.Context(), user.ID, pair)
	writeJSON(w, http.StatusOK, pair)
}

func (s *Server) handleAPIRegister(w http.ResponseWriter, r *http.Request) {
	var body struct {
		FirstName string `json:"first_name"`
		LastName  string `json:"last_name"`
		Username  string `json:"username"` // legacy clients
		Email     string `json:"email"`
		Password  string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Payload inválido"})
		return
	}
	firstName := strings.TrimSpace(body.FirstName)
	lastName := strings.TrimSpace(body.LastName)
	legacyName := firstName == "" && lastName == ""
	if legacyName {
		firstName, lastName = splitLegacyName(body.Username)
	}
	email := normalizeEmail(body.Email)
	if firstName == "" || (lastName == "" && !legacyName) || len(firstName) > 80 || len(lastName) > 80 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Informe nome e sobrenome válidos"})
		return
	}
	if !isValidEmail(email) || len(email) > 120 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "E-mail inválido"})
		return
	}
	if msg := auth.ValidatePassword(body.Password); msg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
		return
	}
	if _, err := s.Repo.GetUserByEmail(r.Context(), email); !errors.Is(err, repository.ErrNotFound) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Email já está em uso"})
		return
	}
	hash, err := auth.HashPassword(body.Password)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro interno"})
		return
	}

	// Without an e-mail round-trip, anyone could register somebody else's address
	// and squat the account (pre-hijacking). When a mailer is configured, defer
	// user creation until the 6-digit code proves ownership of the address.
	if s.Mailer != nil && s.Mailer.Enabled() {
		code, genErr := repository.GenerateSixDigitCode()
		if genErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao gerar código de verificação"})
			return
		}
		payloadBytes, marshalErr := json.Marshal(pendingSignupPayload{
			FirstName:    firstName,
			LastName:     lastName,
			PasswordHash: hash,
		})
		if marshalErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro interno"})
			return
		}
		if err := s.Repo.CreateEmailCode(r.Context(), email, "signup", code, string(payloadBytes), emailCodeTTL); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao iniciar verificação"})
			return
		}
		if err := s.sendAuthCodeEmail(r.Context(), email, "signup", code); err != nil {
			slog.Warn("api signup verification email failed", "err", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Não foi possível enviar o código para este e-mail. Tente novamente."})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"verification_required": true,
			"email":                 email,
			"message":               "Enviamos um código de 6 dígitos para confirmar seu e-mail.",
		})
		return
	}

	user, err := s.Repo.CreateUser(r.Context(), firstName, lastName, email, hash)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao criar usuário"})
		return
	}
	pair, err := auth.GenerateTokenPair(s.Cfg.SecretKey, user.ID, user.DisplayName(), user.TokenVersion)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro interno"})
		return
	}
	s.persistRefreshSession(r.Context(), user.ID, pair)
	writeJSON(w, http.StatusCreated, pair)
}

// handleAPIVerifyEmail completes an API registration by consuming the 6-digit
// code sent to the address. The account is only created after the code proves
// ownership, which prevents e-mail squatting / pre-hijacking.
func (s *Server) handleAPIVerifyEmail(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email string `json:"email"`
		Code  string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Payload inválido"})
		return
	}
	email := normalizeEmail(body.Email)
	code := strings.TrimSpace(body.Code)
	if !isValidEmail(email) || len(code) != 6 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "E-mail ou código inválido"})
		return
	}

	payloadJSON, err := s.Repo.VerifyAndConsumeEmailCode(r.Context(), email, "signup", code)
	if err != nil {
		if errors.Is(err, repository.ErrCodeTooMany) {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Muitas tentativas incorretas. Solicite um novo código."})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Código inválido ou expirado"})
		return
	}

	var pending pendingSignupPayload
	if err := json.Unmarshal([]byte(payloadJSON), &pending); err != nil || pending.FirstName == "" || pending.PasswordHash == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Cadastro pendente inválido"})
		return
	}
	if _, err := s.Repo.GetUserByEmail(r.Context(), email); !errors.Is(err, repository.ErrNotFound) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Email já está em uso"})
		return
	}

	user, err := s.Repo.CreateUser(r.Context(), pending.FirstName, pending.LastName, email, pending.PasswordHash)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao criar usuário"})
		return
	}
	_ = s.Repo.MarkUserEmailVerified(r.Context(), user.ID)
	_, _ = s.Repo.ClaimGuestOrdersForUser(r.Context(), user.ID, user.Email)

	pair, err := auth.GenerateTokenPair(s.Cfg.SecretKey, user.ID, user.DisplayName(), user.TokenVersion)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro interno"})
		return
	}
	s.persistRefreshSession(r.Context(), user.ID, pair)
	writeJSON(w, http.StatusOK, pair)
}

func (s *Server) handleAPIRefresh(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.RefreshToken == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "refresh_token obrigatório"})
		return
	}
	claims, err := auth.ParseToken(s.Cfg.SecretKey, body.RefreshToken, "refresh")
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Token inválido"})
		return
	}
	user, err := s.Repo.GetUserByID(r.Context(), claims.UserID)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Usuário não encontrado"})
		return
	}

	valid, err := s.Repo.ConsumeRefreshSession(r.Context(), claims.UserID, claims.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro interno"})
		return
	}
	if !valid {
		// Reuse of a revoked/rotated token: invalidate every session of the user.
		_ = s.Repo.RevokeAllUserSessions(r.Context(), claims.UserID)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Token revogado"})
		return
	}

	pair, err := auth.GenerateTokenPair(s.Cfg.SecretKey, user.ID, user.DisplayName(), user.TokenVersion)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro interno"})
		return
	}
	s.persistRefreshSession(r.Context(), user.ID, pair)
	writeJSON(w, http.StatusOK, pair)
}

func (s *Server) handleAPIMe(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"id":         u.ID,
		"username":   u.DisplayName(),
		"name":       u.DisplayName(),
		"first_name": u.FirstName,
		"last_name":  u.LastName,
		"email":      u.Email,
		"tax_id":     u.TaxID,
		"cellphone":  u.Cellphone,
	})
}

// handleEmailAvailability powers the live signup check. It intentionally uses
// POST so the CSRF middleware protects it and a dedicated rate limiter applies.
func (s *Server) handleEmailAvailability(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Payload inválido"})
		return
	}
	email := normalizeEmail(body.Email)
	w.Header().Set("Cache-Control", "no-store")
	if !isValidEmail(email) || len(email) > 120 {
		writeJSON(w, http.StatusOK, map[string]any{"valid": false, "available": false})
		return
	}
	_, err := s.Repo.GetUserByEmail(r.Context(), email)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Erro interno"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"valid":     true,
		"available": errors.Is(err, repository.ErrNotFound),
	})
}

func normalizeEmail(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func isValidEmail(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return false
	}
	addr, err := mail.ParseAddress(raw)
	if err != nil {
		return false
	}
	return strings.EqualFold(addr.Address, raw)
}

func splitLegacyName(raw string) (string, string) {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return "", ""
	}
	if len(fields) == 1 {
		return fields[0], ""
	}
	return fields[0], strings.Join(fields[1:], " ")
}
