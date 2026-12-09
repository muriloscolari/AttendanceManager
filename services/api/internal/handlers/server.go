package handlers

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/muriloscolari/attendancemanager/api/internal/auth"
	"github.com/muriloscolari/attendancemanager/api/internal/config"
	"github.com/muriloscolari/attendancemanager/api/internal/mailer"
	"github.com/muriloscolari/attendancemanager/api/internal/mediaclient"
	"github.com/muriloscolari/attendancemanager/api/internal/payment"
	"github.com/muriloscolari/attendancemanager/api/internal/repository"
	"github.com/muriloscolari/attendancemanager/api/internal/security"
	"github.com/muriloscolari/attendancemanager/api/internal/storage"
	"github.com/muriloscolari/attendancemanager/api/internal/telemetry"
	"github.com/muriloscolari/attendancemanager/api/internal/web"
	"golang.org/x/sync/singleflight"
)

type Server struct {
	Cfg            config.Config
	Repo           *repository.Repo
	Storage        *storage.Service
	Media          *mediaclient.Client
	Abacate        *payment.AbacateClient
	MercadoPago    *payment.MercadoPagoClient
	Turnstile      *security.TurnstileVerifier
	GoogleOAuth    *auth.GoogleOAuthClient
	Mailer         mailer.Sender
	Renderer       *web.Renderer
	StaticFS       fs.FS
	BRLoc          *time.Location
	Telemetry      *telemetry.Collector
	LogRing        *telemetry.RingHandler
	mpRefreshGroup singleflight.Group
}

func NewServer(
	cfg config.Config,
	repo *repository.Repo,
	stor *storage.Service,
	media *mediaclient.Client,
	abacate *payment.AbacateClient,
	mp *payment.MercadoPagoClient,
	renderer *web.Renderer,
	webFS embed.FS,
	brLoc *time.Location,
) (*Server, error) {
	staticSub, err := fs.Sub(webFS, "web/static")
	if err != nil {
		return nil, err
	}
	return &Server{
		Cfg:         cfg,
		Repo:        repo,
		Storage:     stor,
		Media:       media,
		Abacate:     abacate,
		MercadoPago: mp,
		Turnstile:   security.NewTurnstileVerifier(cfg.TurnstileSiteKey, cfg.TurnstileSecretKey),
		GoogleOAuth: auth.NewGoogleOAuthClient(cfg.GoogleClientID, cfg.GoogleClientSecret, cfg.GoogleRedirectURI),
		Mailer:      mailer.NewFromConfig(cfg),
		Renderer:    renderer,
		StaticFS:    staticSub,
		BRLoc:       brLoc,
	}, nil
}

func (s *Server) Router() http.Handler {
	r := chi.NewRouter()
	authLimiter := security.NewRateLimiter(10, 10)
	availabilityLimiter := security.NewRateLimiter(60, 30)
	paymentLimiter := security.NewRateLimiter(20, 20)
	scannerLimiter := security.NewRateLimiter(60, 30)
	qrLimiter := security.NewRateLimiter(60, 30)
	pollingLimiter := security.NewRateLimiter(60, 30)
	uploadLimiter := security.NewRateLimiter(15, 10)
	r.Use(security.RealIPMiddleware(s.Cfg.TrustProxyCount))
	r.Use(middleware.Recoverer)
	if s.Telemetry != nil {
		r.Use(s.Telemetry.Middleware())
	}
	r.Use(security.SecurityHeadersMiddleware)
	r.Use(security.MaxBodyMiddleware(s.Cfg.MaxBodyBytes))
	r.Use(auth.OptionalAuthMiddleware(s.Cfg.SecretKey, s.Repo))
	r.Use(security.CSRFMiddleware(s.Cfg.SecretKey, "/webhooks/", "/api/v1/"))

	r.Get("/healthz", s.handleHealthz)
	r.Get("/readyz", s.handleReadyz)
	r.Get("/favicon.ico", s.handleFavicon)
	r.Handle("/static/*", http.StripPrefix("/static/", http.FileServer(http.FS(s.StaticFS))))

	// Main SSR routes
	r.Get("/", s.handleLanding)
	r.Get("/about", s.handleAbout)
	r.With(auth.RequireAuthPage).Get("/dashboard", s.handleDashboard)
	r.With(auth.RequireAuthPage).Get("/quickstart", s.handleQuickStart)
	r.With(auth.RequireAuthPage).Post("/quickstart/skip", s.handleQuickStartSkip)
	r.With(auth.RequireAuthPage, uploadLimiter.Middleware).Post("/quickstart/complete", s.handleQuickStartComplete)
	r.With(auth.RequireAuthPage).Get("/my_invitations", s.handleMyInvitations)
	r.With(auth.RequireAuthPage).HandleFunc("/complete_profile", s.handleCompleteProfile)
	r.Get("/persistent/*", s.handleServePersistentFile)

	// Auth SSR routes
	r.With(authLimiter.Middleware).HandleFunc("/auth/login", s.handleLogin)
	r.With(authLimiter.Middleware).HandleFunc("/auth/signup", s.handleSignup)
	r.With(authLimiter.Middleware).HandleFunc("/auth/verify_email", s.handleVerifySignupEmail)
	r.With(authLimiter.Middleware).Post("/auth/verify_email/resend", s.handleResendSignupCode)
	r.With(authLimiter.Middleware).HandleFunc("/auth/forgot_password", s.handleForgotPassword)
	r.With(authLimiter.Middleware).HandleFunc("/auth/reset_password", s.handleResetPassword)
	r.With(authLimiter.Middleware).Get("/auth/google/login", s.handleGoogleLogin)
	r.With(authLimiter.Middleware).Get("/auth/google/callback", s.handleGoogleCallback)
	r.With(availabilityLimiter.Middleware).Post("/auth/email_availability", s.handleEmailAvailability)
	r.With(auth.RequireAuthPage).Post("/auth/logout", s.handleLogout)

	// Public & Scanner routes
	r.Get("/p/{shareableLinkID}", s.handlePublicPartyPage)
	r.With(authLimiter.Middleware).Post("/scanner", s.handlePublicScanner)
	r.With(scannerLimiter.MiddlewareAll).Get("/scanner", s.handlePublicScanner)
	r.Get("/scanner/forget", s.handleForgetScanner)

	// Party routes
	r.Route("/party", func(pr chi.Router) {
		pr.With(auth.RequireAuthPage).Post("/create", s.handleCreateParty)
		pr.With(auth.RequireAuthPage).Post("/add_collaboration", s.handleAddCollaboration)
		pr.With(auth.RequireAuthPage).Get("/{partyID}", s.handlePartyManager)
		pr.With(auth.RequireAuthPage).Get("/{partyID}/scanner", s.handleAuthorizedPartyScanner)
		pr.With(auth.RequireAuthPage).Post("/{partyID}/delete", s.handleDeleteParty)
		pr.With(auth.RequireAuthPage, uploadLimiter.Middleware).Post("/{partyID}/upload_logo", s.handleUploadLogo)
		pr.With(auth.RequireAuthPage).Post("/{partyID}/update_details", s.handleUpdatePartyDetails)
		pr.With(auth.RequireAuthPage).Post("/{partyID}/toggle_guest_count", s.handleToggleGuestCount)
		pr.With(auth.RequireAuthPage).Post("/{partyID}/sales_pause", s.handleSalesPause)
		pr.With(auth.RequireAuthPage, paymentLimiter.Middleware).Post("/{partyID}/register_guest_for_payment", s.handleRegisterGuestForPayment)

		pr.With(qrLimiter.MiddlewareAll).Get("/qr/{qrHash}.png", s.handleServeQRCode)

		pr.Get("/api/{partyID}/preview_invite", s.handlePreviewInvite)
		pr.Get("/api/{partyID}/stats", s.handleGetStats)
		pr.HandleFunc("/api/{partyID}/font_selection", s.handleFontSelection)
		pr.HandleFunc("/api/{partyID}/guests", s.handleGuests)
		pr.Post("/api/{partyID}/guests/{qrHash}/enter", s.handleMarkEntered)
		pr.Get("/api/{partyID}/checkin_data", s.handleCheckinData)
		pr.Put("/api/{partyID}/guests/{qrHash}/edit", s.handleEditGuestName)
		pr.Put("/api/{partyID}/guests/{qrHash}/toggle_entry", s.handleToggleEntryManually)
		pr.Delete("/api/{partyID}/guests/{qrHash}", s.handleDeleteGuest)
		pr.Get("/api/{partyID}/export/csv", s.handleExportCSV)
		pr.Get("/api/{partyID}/export/pdf", s.handleExportPDF)

		pr.Get("/api/{partyID}/tiers", s.handleListTiers)
		pr.Post("/api/{partyID}/tiers", s.handleCreateTier)
		pr.Put("/api/{partyID}/tiers/{tierID}", s.handleUpdateTier)
		pr.Delete("/api/{partyID}/tiers/{tierID}", s.handleDeleteTier)

		pr.Get("/api/{partyID}/coupons", s.handleListCoupons)
		pr.Post("/api/{partyID}/coupons", s.handleCreateCoupon)
		pr.Put("/api/{partyID}/coupons/{couponID}", s.handleUpdateCoupon)
		pr.Delete("/api/{partyID}/coupons/{couponID}", s.handleDeleteCoupon)
		pr.Get("/api/{partyID}/coupons/stats", s.handleCouponStats)
	})

	// Mercado Pago OAuth routes (support both /integrations/mercadopago/* and /oauth/mercadopago/*)
	r.With(auth.RequireAuthPage).Get("/integrations/mercadopago/connect", s.handleMercadoPagoConnect)
	r.With(auth.RequireAuthPage).Get("/integrations/mercadopago/callback", s.handleMercadoPagoCallback)
	r.With(auth.RequireAuthPage).Post("/integrations/mercadopago/disconnect", s.handleMercadoPagoDisconnect)
	r.With(auth.RequireAuthPage).Get("/oauth/mercadopago/connect", s.handleMercadoPagoConnect)
	r.With(auth.RequireAuthPage).Post("/oauth/mercadopago/disconnect", s.handleMercadoPagoDisconnect)

	// Payment routes
	r.With(paymentLimiter.Middleware).HandleFunc("/buy_ticket/owner_invite/{purchaseLinkID}", s.handleBuyTicketOwnerInvite)
	r.With(paymentLimiter.Middleware).HandleFunc("/buy_ticket/party/{partyID}", s.handleBuyTicketPublic)
	r.With(paymentLimiter.Middleware).Post("/buy_ticket/party/{partyID}/validate_coupon", s.handleValidateCoupon)
	r.Get("/show_ticket_order/{orderToken}", s.handleShowTicketOrder)
	r.Post("/show_ticket_order/{orderToken}/guests/{qrHash}/name", s.handleRenameOrderGuest)
	r.With(paymentLimiter.Middleware).Post("/show_ticket_order/{orderToken}/resend_email", s.handleResendOrderEmail)
	r.With(paymentLimiter.Middleware).HandleFunc("/tickets/recover", s.handleRecoverTickets)
	r.With(auth.RequireAuthPage).Get("/tickets/claim/{orderToken}", s.handleClaimOrder)
	r.With(pollingLimiter.MiddlewareAll).Get("/payment/check_order_status/{orderToken}", s.handleCheckOrderStatus)
	r.Get("/show_ticket_payment/{paymentToken}", s.handleShowTicketPayment)
	r.With(pollingLimiter.MiddlewareAll).Get("/payment/check_status/{paymentToken}", s.handleCheckPaymentStatus)
	r.Post("/webhooks/abacatepay", s.handleAbacatepayWebhook)
	r.Post("/webhooks/mercadopago", s.handleMercadoPagoWebhook)

	// Mobile / API v1 JWT endpoints
	r.Route("/api/v1", func(ar chi.Router) {
		ar.With(authLimiter.Middleware).Post("/auth/login", s.handleAPILogin)
		ar.With(authLimiter.Middleware).Post("/auth/register", s.handleAPIRegister)
		ar.With(authLimiter.Middleware).Post("/auth/verify_email", s.handleAPIVerifyEmail)
		ar.With(authLimiter.Middleware).Post("/auth/refresh", s.handleAPIRefresh)
		ar.With(auth.RequireAuthAPI).Get("/me", s.handleAPIMe)
	})

	return r
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	data, err := fs.ReadFile(s.StaticFS, "logo.png")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(data)
}

// handleReadyz reports whether the API can serve traffic: the database must be
// reachable and the media service must be healthy.
func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	checks := map[string]string{}
	status := http.StatusOK

	if err := s.Repo.Ping(ctx); err != nil {
		checks["database"] = "error"
		status = http.StatusServiceUnavailable
	} else {
		checks["database"] = "ok"
	}

	if err := s.Media.Health(ctx); err != nil {
		checks["media"] = "error"
		status = http.StatusServiceUnavailable
	} else {
		checks["media"] = "ok"
	}

	state := "ok"
	if status != http.StatusOK {
		state = "unavailable"
	}
	writeJSON(w, status, map[string]any{"status": state, "checks": checks})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
