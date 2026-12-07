package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultGoogleAuthURL     = "https://accounts.google.com/o/oauth2/v2/auth"
	defaultGoogleTokenURL    = "https://oauth2.googleapis.com/token" //nolint:gosec // public Google OAuth token endpoint
	defaultGoogleUserInfoURL = "https://openidconnect.googleapis.com/v1/userinfo"
)

// GoogleUserInfo represents the OIDC userinfo payload returned by Google.
type GoogleUserInfo struct {
	Sub           string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	GivenName     string `json:"given_name"`
	FamilyName    string `json:"family_name"`
	Name          string `json:"name"`
}

// GoogleOAuthClient handles Google OAuth 2.0 + PKCE authorization and OIDC userinfo lookup.
type GoogleOAuthClient struct {
	clientID     string
	clientSecret string
	redirectURI  string
	authURL      string
	tokenURL     string
	userInfoURL  string
	httpClient   *http.Client
}

// NewGoogleOAuthClient constructs a GoogleOAuthClient from the application config.
func NewGoogleOAuthClient(clientID, clientSecret, redirectURI string) *GoogleOAuthClient {
	return &GoogleOAuthClient{
		clientID:     strings.TrimSpace(clientID),
		clientSecret: strings.TrimSpace(clientSecret),
		redirectURI:  strings.TrimSpace(redirectURI),
		authURL:      defaultGoogleAuthURL,
		tokenURL:     defaultGoogleTokenURL,
		userInfoURL:  defaultGoogleUserInfoURL,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

// Enabled reports whether Google OAuth is fully configured.
func (c *GoogleOAuthClient) Enabled() bool {
	return c != nil && c.clientID != "" && c.clientSecret != "" && c.redirectURI != ""
}

// SetEndpointsForTest overrides the Google OAuth/OIDC URLs in tests.
func (c *GoogleOAuthClient) SetEndpointsForTest(authURL, tokenURL, userInfoURL string) {
	c.authURL = authURL
	c.tokenURL = tokenURL
	c.userInfoURL = userInfoURL
}

// GeneratePKCEPair returns a random code_verifier and its S256 code_challenge.
func GeneratePKCEPair() (verifier string, challenge string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	verifier = base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

// BuildAuthorizationURL builds the Google OAuth 2.0 consent URL with PKCE.
func (c *GoogleOAuthClient) BuildAuthorizationURL(state, codeChallenge string) (string, error) {
	if !c.Enabled() {
		return "", errors.New("google oauth is not configured")
	}
	u, err := url.Parse(c.authURL)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("client_id", c.clientID)
	q.Set("redirect_uri", c.redirectURI)
	q.Set("response_type", "code")
	q.Set("scope", "openid email profile")
	q.Set("state", state)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	q.Set("prompt", "select_account")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// ExchangeCode exchanges an authorization code and PKCE verifier for an access token.
func (c *GoogleOAuthClient) ExchangeCode(ctx context.Context, code, codeVerifier string) (string, error) {
	if !c.Enabled() {
		return "", errors.New("google oauth is not configured")
	}
	form := url.Values{}
	form.Set("code", code)
	form.Set("client_id", c.clientID)
	form.Set("client_secret", c.clientSecret)
	form.Set("redirect_uri", c.redirectURI)
	form.Set("grant_type", "authorization_code")
	form.Set("code_verifier", codeVerifier)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient.Do(req) //nolint:gosec // tokenURL is a fixed Google endpoint (or test mock)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("google token exchange returned status %d", resp.StatusCode)
	}

	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		return "", err
	}
	if tok.AccessToken == "" {
		return "", errors.New("google token response missing access_token")
	}
	return tok.AccessToken, nil
}

// FetchUserInfo retrieves the authenticated user's profile from Google's OIDC userinfo endpoint.
func (c *GoogleOAuthClient) FetchUserInfo(ctx context.Context, accessToken string) (*GoogleUserInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.userInfoURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := c.httpClient.Do(req) //nolint:gosec // userInfoURL is a fixed Google endpoint (or test mock)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("google userinfo returned status %d", resp.StatusCode)
	}

	var info GoogleUserInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return nil, err
	}
	if strings.TrimSpace(info.Sub) == "" || strings.TrimSpace(info.Email) == "" {
		return nil, errors.New("google userinfo missing sub or email")
	}
	return &info, nil
}
