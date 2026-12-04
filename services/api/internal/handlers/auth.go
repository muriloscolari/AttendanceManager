package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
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
		email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
		password := r.FormValue("password")

		user, err := s.Repo.GetUserByEmail(r.Context(), email)
		if err == nil && password != "" && auth.VerifyPassword(password, user.PasswordHash) {
			pair, err := auth.GenerateTokenPair(s.Cfg.SecretKey, user.ID, user.Username)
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
		username := strings.TrimSpace(r.FormValue("username"))
		email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
		password := r.FormValue("password")

		redirectBack := "/auth/signup"
		if nextPage != "" {
			redirectBack += "?next=" + url.QueryEscape(nextPage)
		}

		if username == "" || email == "" || len(password) < 8 {
			web.AddFlash(w, "danger", "Informe usuário, email e uma senha com pelo menos 8 caracteres.", s.Cfg.SessionCookieSecure)
			http.Redirect(w, r, redirectBack, http.StatusFound) //nolint:gosec // fixed local path
			return
		}
		if len(username) > 80 || len(email) > 120 {
			web.AddFlash(w, "danger", "Usuário ou email muito longo.", s.Cfg.SessionCookieSecure)
			http.Redirect(w, r, redirectBack, http.StatusFound) //nolint:gosec // fixed local path
			return
		}

		if _, err := s.Repo.GetUserByUsername(r.Context(), username); !errors.Is(err, repository.ErrNotFound) {
			web.AddFlash(w, "danger", "Este nome de usuário já existe.", s.Cfg.SessionCookieSecure)
			http.Redirect(w, r, redirectBack, http.StatusFound)
			return
		}
		if _, err := s.Repo.GetUserByEmail(r.Context(), email); !errors.Is(err, repository.ErrNotFound) {
			web.AddFlash(w, "danger", "Este email já está em uso.", s.Cfg.SessionCookieSecure)
			http.Redirect(w, r, redirectBack, http.StatusFound)
			return
		}

		hash, err := auth.HashPassword(password)
		if err != nil {
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		user, err := s.Repo.CreateUser(r.Context(), username, email, hash)
		if err != nil {
			http.Error(w, "Erro ao criar usuário", http.StatusInternalServerError)
			return
		}

		pair, err := auth.GenerateTokenPair(s.Cfg.SecretKey, user.ID, user.Username)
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
	pair, err := auth.GenerateTokenPair(s.Cfg.SecretKey, user.ID, user.Username)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro interno"})
		return
	}
	s.persistRefreshSession(r.Context(), user.ID, pair)
	writeJSON(w, http.StatusOK, pair)
}

func (s *Server) handleAPIRegister(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Payload inválido"})
		return
	}
	username := strings.TrimSpace(body.Username)
	email := strings.ToLower(strings.TrimSpace(body.Email))
	if username == "" || email == "" || len(body.Password) < 8 || len(username) > 80 || len(email) > 120 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Dados inválidos"})
		return
	}
	if _, err := s.Repo.GetUserByUsername(r.Context(), username); !errors.Is(err, repository.ErrNotFound) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Usuário já existe"})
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
	user, err := s.Repo.CreateUser(r.Context(), username, email, hash)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro ao criar usuário"})
		return
	}
	pair, err := auth.GenerateTokenPair(s.Cfg.SecretKey, user.ID, user.Username)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro interno"})
		return
	}
	s.persistRefreshSession(r.Context(), user.ID, pair)
	writeJSON(w, http.StatusCreated, pair)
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

	pair, err := auth.GenerateTokenPair(s.Cfg.SecretKey, user.ID, user.Username)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Erro interno"})
		return
	}
	s.persistRefreshSession(r.Context(), user.ID, pair)
	writeJSON(w, http.StatusOK, pair)
}

func (s *Server) handleAPIMe(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	writeJSON(w, http.StatusOK, u)
}
