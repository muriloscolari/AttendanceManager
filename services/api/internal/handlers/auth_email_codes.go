package handlers

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/muriloscolari/attendancemanager/api/internal/auth"
	"github.com/muriloscolari/attendancemanager/api/internal/mailer"
	"github.com/muriloscolari/attendancemanager/api/internal/repository"
	"github.com/muriloscolari/attendancemanager/api/internal/security"
	"github.com/muriloscolari/attendancemanager/api/internal/web"
)

const (
	pendingAuthCookieName = "entriq_pending_auth"
	emailCodeTTL          = 15 * time.Minute
)

type pendingSignupPayload struct {
	FirstName    string `json:"first_name"`
	LastName     string `json:"last_name"`
	PasswordHash string `json:"password_hash"`
	NextPage     string `json:"next_page,omitempty"`
	Nonce        string `json:"nonce"`
}

type pendingAuthCookie struct {
	Email     string `json:"email"`
	Purpose   string `json:"purpose"`
	Nonce     string `json:"nonce"`
	CreatedAt int64  `json:"created_at"`
}

func generatePendingNonce() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf[:]), nil
}

func (s *Server) setPendingAuthCookie(w http.ResponseWriter, email, purpose, nonce string) {
	raw, err := json.Marshal(pendingAuthCookie{
		Email:     strings.ToLower(strings.TrimSpace(email)),
		Purpose:   purpose,
		Nonce:     nonce,
		CreatedAt: time.Now().Unix(),
	})
	if err != nil {
		return
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, []byte(s.Cfg.SecretKey))
	mac.Write([]byte("pending_auth:" + payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // cookie flags set explicitly
		Name:     pendingAuthCookieName,
		Value:    payload + "." + sig,
		Path:     "/",
		MaxAge:   int(emailCodeTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.Cfg.SessionCookieSecure,
	})
}

func (s *Server) readPendingAuthCookie(r *http.Request, expectedPurpose string) (string, string, bool) {
	c, err := r.Cookie(pendingAuthCookieName)
	if err != nil || c.Value == "" {
		return "", "", false
	}
	parts := strings.SplitN(c.Value, ".", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	mac := hmac.New(sha256.New, []byte(s.Cfg.SecretKey))
	mac.Write([]byte("pending_auth:" + parts[0]))
	expectedSig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(parts[1]), []byte(expectedSig)) {
		return "", "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", "", false
	}
	var data pendingAuthCookie
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", "", false
	}
	if data.Purpose != expectedPurpose || (expectedPurpose == "signup" && data.Nonce == "") || time.Now().Unix()-data.CreatedAt > int64(emailCodeTTL.Seconds()) {
		return "", "", false
	}
	return data.Email, data.Nonce, true
}

func (s *Server) clearPendingAuthCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // cookie flags set explicitly
		Name:     pendingAuthCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.Cfg.SessionCookieSecure,
	})
}

func (s *Server) sendAuthCodeEmail(ctx context.Context, toEmail, purpose, code string) error {
	if s.Mailer == nil || !s.Mailer.Enabled() {
		return nil
	}
	subj, htmlBody, textBody, err := mailer.RenderAuthCodeEmail(purpose, code)
	if err != nil {
		return err
	}
	return s.Mailer.Send(ctx, mailer.Message{
		To:      toEmail,
		Subject: subj,
		HTML:    htmlBody,
		Text:    textBody,
	})
}

func (s *Server) handleVerifySignupEmail(w http.ResponseWriter, r *http.Request) {
	email, cookieNonce, ok := s.readPendingAuthCookie(r, "signup")
	if !ok {
		web.AddFlash(w, "warning", "Sua sessão de verificação expirou. Preencha o cadastro novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/signup", http.StatusFound)
		return
	}

	if r.Method == http.MethodGet {
		s.Renderer.Render(w, r, "verify_email.html", map[string]any{
			"email": email,
		})
		return
	}

	code := strings.TrimSpace(r.FormValue("code"))
	payloadJSON, err := s.Repo.VerifyAndConsumeEmailCode(r.Context(), email, "signup", code)
	if err != nil {
		msg := "Código inválido ou expirado. Confira seu e-mail ou solicite um novo código."
		if errors.Is(err, repository.ErrCodeTooMany) {
			msg = "Muitas tentativas incorretas. Solicite um novo código."
		}
		s.Renderer.Render(w, r, "verify_email.html", map[string]any{
			"email":          email,
			"flash_messages": []web.FlashMessage{{Category: "danger", Message: msg}},
		})
		return
	}

	var pending pendingSignupPayload
	if err := json.Unmarshal([]byte(payloadJSON), &pending); err != nil {
		http.Error(w, "Erro ao processar cadastro", http.StatusInternalServerError)
		return
	}
	if pending.Nonce == "" || subtle.ConstantTimeCompare([]byte(pending.Nonce), []byte(cookieNonce)) != 1 {
		s.clearPendingAuthCookie(w)
		web.AddFlash(w, "warning", "Sessão de cadastro substituída ou inválida. Preencha o cadastro novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/signup", http.StatusFound)
		return
	}

	// Re-check uniqueness in case another tab completed signup first.
	if _, err := s.Repo.GetUserByEmail(r.Context(), email); !errors.Is(err, repository.ErrNotFound) {
		s.clearPendingAuthCookie(w)
		web.AddFlash(w, "info", "Esta conta já foi verificada. Faça login.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	user, err := s.Repo.CreateUser(r.Context(), pending.FirstName, pending.LastName, email, pending.PasswordHash)
	if err != nil {
		http.Error(w, "Erro ao criar usuário", http.StatusInternalServerError)
		return
	}
	_ = s.Repo.MarkUserEmailVerified(r.Context(), user.ID)

	// Email is verified via the 6-digit code, so guest-checkout tickets for
	// this email can safely be linked to the new account.
	_, _ = s.Repo.ClaimGuestOrdersForUser(r.Context(), user.ID, user.Email)

	pair, err := auth.GenerateTokenPair(s.Cfg.SecretKey, user.ID, user.DisplayName(), user.TokenVersion)
	if err != nil {
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	s.clearPendingAuthCookie(w)
	s.persistRefreshSession(r.Context(), user.ID, pair)
	auth.SetAuthCookies(w, pair, s.Cfg.SessionCookieSecure)
	web.AddFlash(w, "success", "E-mail verificado e conta criada com sucesso!", s.Cfg.SessionCookieSecure)
	target := security.SafeRedirectTarget(pending.NextPage, r.Host, "/dashboard")
	http.Redirect(w, r, target, http.StatusFound) //nolint:gosec // sanitized by SafeRedirectTarget
}

func (s *Server) handleResendSignupCode(w http.ResponseWriter, r *http.Request) {
	email, cookieNonce, ok := s.readPendingAuthCookie(r, "signup")
	if !ok {
		web.AddFlash(w, "warning", "Sua sessão de verificação expirou. Preencha o cadastro novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/signup", http.StatusFound)
		return
	}
	payloadJSON, err := s.Repo.GetPendingEmailCodePayload(r.Context(), email, "signup")
	if err != nil {
		web.AddFlash(w, "warning", "Não há cadastro pendente ativo para reenviar. Preencha novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/signup", http.StatusFound)
		return
	}
	var pending pendingSignupPayload
	if err := json.Unmarshal([]byte(payloadJSON), &pending); err != nil || pending.Nonce == "" ||
		subtle.ConstantTimeCompare([]byte(pending.Nonce), []byte(cookieNonce)) != 1 {
		s.clearPendingAuthCookie(w)
		web.AddFlash(w, "warning", "Sessão de cadastro substituída ou inválida. Preencha o cadastro novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/signup", http.StatusFound)
		return
	}
	code, err := repository.GenerateSixDigitCode()
	if err != nil {
		http.Error(w, "Erro interno", http.StatusInternalServerError)
		return
	}
	if err := s.Repo.CreateEmailCode(r.Context(), email, "signup", code, payloadJSON, emailCodeTTL); err != nil {
		http.Error(w, "Erro interno", http.StatusInternalServerError)
		return
	}
	if err := s.sendAuthCodeEmail(r.Context(), email, "signup", code); err != nil {
		slog.Warn("resend signup code failed", "err", err)
		web.AddFlash(w, "danger", "Não foi possível reenviar o código agora.", s.Cfg.SessionCookieSecure)
	} else {
		s.setPendingAuthCookie(w, email, "signup", cookieNonce)
		web.AddFlash(w, "success", "Novo código enviado para "+email+".", s.Cfg.SessionCookieSecure)
	}
	http.Redirect(w, r, "/auth/verify_email", http.StatusFound)
}

func (s *Server) handleForgotPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.Renderer.Render(w, r, "forgot_password.html", map[string]any{
			"email_enabled": s.Mailer != nil && s.Mailer.Enabled(),
		})
		return
	}

	email := normalizeEmail(r.FormValue("email"))
	if !s.verifyTurnstile(r) {
		s.Renderer.Render(w, r, "forgot_password.html", map[string]any{
			"email":          email,
			"email_enabled":  s.Mailer != nil && s.Mailer.Enabled(),
			"flash_messages": []web.FlashMessage{{Category: "danger", Message: "Falha na verificação anti-bot. Tente novamente."}},
		})
		return
	}
	if !isValidEmail(email) {
		s.Renderer.Render(w, r, "forgot_password.html", map[string]any{
			"email":          email,
			"email_enabled":  s.Mailer != nil && s.Mailer.Enabled(),
			"flash_messages": []web.FlashMessage{{Category: "danger", Message: "Informe um e-mail válido."}},
		})
		return
	}

	if s.Mailer != nil && s.Mailer.Enabled() {
		if user, err := s.Repo.GetUserByEmail(r.Context(), email); err == nil && user != nil {
			if code, genErr := repository.GenerateSixDigitCode(); genErr == nil {
				if saveErr := s.Repo.CreateEmailCode(r.Context(), email, "password_reset", code, "", emailCodeTTL); saveErr == nil {
					if sendErr := s.sendAuthCodeEmail(r.Context(), email, "password_reset", code); sendErr != nil {
						slog.Warn("password reset email failed", "err", sendErr)
					}
				}
			}
		}
	}

	s.setPendingAuthCookie(w, email, "password_reset", "")
	web.AddFlash(w, "info", "Se este e-mail estiver cadastrado, enviaremos um código de 6 dígitos em instantes.", s.Cfg.SessionCookieSecure)
	http.Redirect(w, r, "/auth/reset_password", http.StatusFound)
}

func (s *Server) handleResetPassword(w http.ResponseWriter, r *http.Request) {
	cookieEmail, _, _ := s.readPendingAuthCookie(r, "password_reset")

	if r.Method == http.MethodGet {
		s.Renderer.Render(w, r, "reset_password.html", map[string]any{
			"email": cookieEmail,
		})
		return
	}

	email := normalizeEmail(r.FormValue("email"))
	if email == "" {
		email = cookieEmail
	}
	code := strings.TrimSpace(r.FormValue("code"))
	password := r.FormValue("password")
	confirmPassword := r.FormValue("confirm_password")

	renderErr := func(msg string) {
		s.Renderer.Render(w, r, "reset_password.html", map[string]any{
			"email":          email,
			"flash_messages": []web.FlashMessage{{Category: "danger", Message: msg}},
		})
	}

	if !isValidEmail(email) {
		renderErr("Informe um e-mail válido.")
		return
	}
	if password != confirmPassword {
		renderErr("As senhas não coincidem.")
		return
	}
	if msg := auth.ValidatePassword(password); msg != "" {
		renderErr(msg)
		return
	}

	if _, err := s.Repo.VerifyAndConsumeEmailCode(r.Context(), email, "password_reset", code); err != nil {
		msg := "Código inválido ou expirado."
		if errors.Is(err, repository.ErrCodeTooMany) {
			msg = "Muitas tentativas incorretas. Solicite um novo código."
		}
		renderErr(msg)
		return
	}

	user, err := s.Repo.GetUserByEmail(r.Context(), email)
	if err != nil {
		renderErr("Não foi possível localizar esta conta.")
		return
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		http.Error(w, "Erro interno", http.StatusInternalServerError)
		return
	}
	if err := s.Repo.UpdateUserPassword(r.Context(), user.ID, hash); err != nil {
		http.Error(w, "Erro ao atualizar senha", http.StatusInternalServerError)
		return
	}
	_ = s.Repo.RevokeAllUserSessions(r.Context(), user.ID)
	s.clearPendingAuthCookie(w)
	web.AddFlash(w, "success", "Senha redefinida com sucesso! Faça login com sua nova senha.", s.Cfg.SessionCookieSecure)
	http.Redirect(w, r, "/auth/login", http.StatusFound)
}
