package handlers

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/muriloscolari/attendancemanager/api/internal/auth"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
	"github.com/muriloscolari/attendancemanager/api/internal/repository"
	"github.com/muriloscolari/attendancemanager/api/internal/security"
	"github.com/muriloscolari/attendancemanager/api/internal/web"
)

const googleOAuthCookieName = "google_oauth_ctx"

type googleOAuthContext struct {
	State        string `json:"state"`
	CodeVerifier string `json:"code_verifier"`
	Next         string `json:"next"`
	CreatedAt    int64  `json:"created_at"`
}

func clientIPFromRequest(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func (s *Server) verifyTurnstile(r *http.Request) bool {
	if s.Turnstile == nil || !s.Turnstile.Enabled() {
		return true
	}
	token := r.FormValue("cf-turnstile-response")
	ok, err := s.Turnstile.Verify(r.Context(), token, clientIPFromRequest(r))
	if err != nil {
		slog.Warn("turnstile verification error", "err", err)
		return false
	}
	return ok
}

func (s *Server) signGoogleOAuthCookie(ctxData googleOAuthContext) (string, error) {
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

func (s *Server) verifyGoogleOAuthCookie(cookieVal string) (googleOAuthContext, bool) {
	parts := strings.SplitN(cookieVal, ".", 2)
	if len(parts) != 2 {
		return googleOAuthContext{}, false
	}
	mac := hmac.New(sha256.New, []byte(s.Cfg.SecretKey))
	mac.Write([]byte(parts[0]))
	expectedSig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expectedSig), []byte(parts[1])) {
		return googleOAuthContext{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return googleOAuthContext{}, false
	}
	var out googleOAuthContext
	if err := json.Unmarshal(raw, &out); err != nil {
		return googleOAuthContext{}, false
	}
	return out, true
}

func (s *Server) handleGoogleLogin(w http.ResponseWriter, r *http.Request) {
	if auth.UserFromContext(r.Context()) != nil {
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}
	if s.GoogleOAuth == nil || !s.GoogleOAuth.Enabled() {
		web.AddFlash(w, "warning", "Login com Google não está configurado neste ambiente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	nextTarget := security.SafeRedirectTarget(r.URL.Query().Get("next"), r.Host, "/dashboard")
	state := randomURLToken(32)
	verifier, challenge, err := auth.GeneratePKCEPair()
	if err != nil {
		web.AddFlash(w, "danger", "Erro ao iniciar login com Google.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	cookieVal, err := s.signGoogleOAuthCookie(googleOAuthContext{
		State:        state,
		CodeVerifier: verifier,
		Next:         nextTarget,
		CreatedAt:    time.Now().Unix(),
	})
	if err != nil {
		web.AddFlash(w, "danger", "Erro ao iniciar sessão de login com Google.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure/HttpOnly/SameSite set explicitly
		Name:     googleOAuthCookieName,
		Value:    cookieVal,
		Path:     "/",
		MaxAge:   600,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.Cfg.SessionCookieSecure,
	})

	authURL, err := s.GoogleOAuth.BuildAuthorizationURL(state, challenge)
	if err != nil {
		web.AddFlash(w, "danger", "Falha ao montar URL de autenticação do Google.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}
	http.Redirect(w, r, authURL, http.StatusFound) //nolint:gosec // Google authorization URL built by GoogleOAuthClient
}

func (s *Server) handleGoogleCallback(w http.ResponseWriter, r *http.Request) {
	if s.GoogleOAuth == nil || !s.GoogleOAuth.Enabled() {
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	cookie, err := r.Cookie(googleOAuthCookieName)
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // cookie flags set explicitly
		Name:     googleOAuthCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.Cfg.SessionCookieSecure,
	})
	if err != nil || cookie.Value == "" {
		web.AddFlash(w, "danger", "Sessão de login com Google inválida ou expirada. Tente novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	oauthCtx, ok := s.verifyGoogleOAuthCookie(cookie.Value)
	if !ok {
		web.AddFlash(w, "danger", "Sessão de login com Google inválida ou expirada. Tente novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	if errParam := strings.TrimSpace(r.URL.Query().Get("error")); errParam != "" {
		web.AddFlash(w, "warning", "Login com Google cancelado.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	if time.Now().Unix()-oauthCtx.CreatedAt > 600 {
		web.AddFlash(w, "warning", "O tempo para concluir o login com Google expirou. Tente novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	returnedState := r.URL.Query().Get("state")
	if oauthCtx.State == "" || returnedState == "" || !hmac.Equal([]byte(oauthCtx.State), []byte(returnedState)) {
		web.AddFlash(w, "danger", "Validação de segurança (state) falhou. Tente novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		web.AddFlash(w, "danger", "Código de autorização do Google não foi recebido.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	accessToken, err := s.GoogleOAuth.ExchangeCode(r.Context(), code, oauthCtx.CodeVerifier)
	if err != nil {
		slog.Warn("google oauth exchange failed", "err", err)
		web.AddFlash(w, "danger", "Não foi possível concluir o login com Google. Tente novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	info, err := s.GoogleOAuth.FetchUserInfo(r.Context(), accessToken)
	if err != nil {
		slog.Warn("google userinfo failed", "err", err)
		web.AddFlash(w, "danger", "Não foi possível obter seus dados do Google. Tente novamente.", s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	user, err := s.resolveGoogleUser(r, info)
	if err != nil {
		web.AddFlash(w, "danger", err.Error(), s.Cfg.SessionCookieSecure)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	pair, err := auth.GenerateTokenPair(s.Cfg.SecretKey, user.ID, user.DisplayName(), user.TokenVersion)
	if err != nil {
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	s.persistRefreshSession(r.Context(), user.ID, pair)
	auth.SetAuthCookies(w, pair, s.Cfg.SessionCookieSecure)
	if info.EmailVerified {
		_, _ = s.Repo.ClaimGuestOrdersForUser(r.Context(), user.ID, user.Email)
	}

	target := security.SafeRedirectTarget(oauthCtx.Next, r.Host, "/dashboard")
	http.Redirect(w, r, target, http.StatusFound) //nolint:gosec // sanitized by SafeRedirectTarget
}

func (s *Server) resolveGoogleUser(r *http.Request, info *auth.GoogleUserInfo) (*models.User, error) {
	ctx := r.Context()
	if user, err := s.Repo.GetUserByGoogleSub(ctx, info.Sub); err == nil {
		return user, nil
	} else if !errors.Is(err, repository.ErrNotFound) {
		return nil, errors.New("erro ao consultar conta do usuário")
	}

	email := normalizeEmail(info.Email)
	if !isValidEmail(email) || len(email) > 120 {
		return nil, errors.New("e-mail retornado pelo Google é inválido")
	}
	if !info.EmailVerified {
		return nil, errors.New("seu e-mail do Google precisa estar verificado para continuar")
	}

	if existing, err := s.Repo.GetUserByEmail(ctx, email); err == nil {
		unverified := existing.EmailVerifiedAt == nil
		if linkErr := s.Repo.LinkGoogleAccount(ctx, existing.ID, info.Sub, unverified); linkErr != nil {
			return nil, errors.New("não foi possível vincular sua conta Google")
		}
		if unverified {
			// Clear any pre-hijacked password/sessions created before email ownership was proven.
			existing.PasswordHash = ""
			_ = s.Repo.RevokeAllUserSessions(ctx, existing.ID)
			// RevokeAllUserSessions bumps token_version, so the in-memory user is
			// stale. Reload it before issuing tokens, otherwise the access token
			// we hand out fails the token_version check on the very next request.
			if reloaded, reloadErr := s.Repo.GetUserByID(ctx, existing.ID); reloadErr == nil {
				existing = reloaded
			}
		}
		sub := info.Sub
		existing.GoogleSub = &sub
		return existing, nil
	} else if !errors.Is(err, repository.ErrNotFound) {
		return nil, errors.New("erro ao verificar e-mail existente")
	}

	firstName, lastName := extractGoogleNames(info, email)
	created, err := s.Repo.CreateGoogleUser(ctx, firstName, lastName, email, info.Sub)
	if err != nil {
		return nil, errors.New("não foi possível criar sua conta com Google")
	}
	return created, nil
}

func extractGoogleNames(info *auth.GoogleUserInfo, email string) (string, string) {
	firstName := strings.TrimSpace(info.GivenName)
	lastName := strings.TrimSpace(info.FamilyName)
	if firstName == "" && strings.TrimSpace(info.Name) != "" {
		firstName, lastName = splitLegacyName(info.Name)
	}
	if firstName == "" {
		localPart := strings.SplitN(email, "@", 2)[0]
		firstName = localPart
	}
	if len(firstName) > 80 {
		firstName = firstName[:80]
	}
	if len(lastName) > 80 {
		lastName = lastName[:80]
	}
	return firstName, lastName
}
