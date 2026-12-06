package githubapp

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// refreshBefore is how long before expiry a token is replaced, so a review
// never starts with a token that runs out halfway.
const refreshBefore = 5 * time.Minute

// tokenCache keeps one access token per installation (a repo owner that
// installed the app). Tokens last an hour; we reuse them until they're close
// to running out, and only fetch one new token at a time per installation.
type tokenCache struct {
	appID   int64
	key     *rsa.PrivateKey
	baseURL string // e.g. https://api.github.com/
	http    *http.Client
	now     func() time.Time

	mu      sync.Mutex
	entries map[int64]*tokenEntry
}

// tokenEntry is one installation's token. Its lock makes other requests
// wait while one of them fetches a new token.
type tokenEntry struct {
	mu      sync.Mutex
	token   string
	expires time.Time
}

// newTokenCache makes an empty token cache for the app.
func newTokenCache(appID int64, key *rsa.PrivateKey, baseURL string, client *http.Client) *tokenCache {
	return &tokenCache{appID: appID, key: key, baseURL: baseURL, http: client, now: time.Now, entries: map[int64]*tokenEntry{}}
}

// Token returns a valid access token for the installation, fetching a new
// one if there's none or it's about to expire.
func (c *tokenCache) Token(ctx context.Context, installationID int64) (string, error) {
	c.mu.Lock()
	e, ok := c.entries[installationID]
	if !ok {
		e = &tokenEntry{}
		c.entries[installationID] = e
	}
	c.mu.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.token != "" && c.now().Add(refreshBefore).Before(e.expires) {
		return e.token, nil
	}
	token, expires, err := c.fetch(ctx, installationID)
	if err != nil {
		return "", err
	}
	e.token, e.expires = token, expires
	return token, nil
}

// Forget drops an installation's token, e.g. after GitHub rejected it.
// The next request fetches a fresh one.
func (c *tokenCache) Forget(installationID int64) {
	c.mu.Lock()
	e := c.entries[installationID]
	c.mu.Unlock()
	if e != nil {
		e.mu.Lock()
		e.token = ""
		e.mu.Unlock()
	}
}

// fetch asks GitHub for a new installation token, signing in with the app's key.
func (c *tokenCache) fetch(ctx context.Context, installationID int64) (string, time.Time, error) {
	jwt, err := appJWT(c.appID, c.key, c.now())
	if err != nil {
		return "", time.Time{}, err
	}
	url := fmt.Sprintf("%s/app/installations/%d/access_tokens", strings.TrimSuffix(c.baseURL, "/"), installationID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/vnd.github+json")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("get installation token: %w", err)
	}
	defer resp.Body.Close()
	// 404: the app was uninstalled; 403: it was suspended. Retrying won't help.
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden {
		return "", time.Time{}, fmt.Errorf("get installation token: %w: GitHub replied %s", ErrNotFound, resp.Status)
	}
	if resp.StatusCode != http.StatusCreated {
		return "", time.Time{}, fmt.Errorf("get installation token: GitHub replied %s", resp.Status)
	}
	var body struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", time.Time{}, fmt.Errorf("get installation token: %w", err)
	}
	if body.Token == "" {
		return "", time.Time{}, fmt.Errorf("get installation token: empty token")
	}
	return body.Token, body.ExpiresAt, nil
}

// appSlug asks GitHub for the app's short name (e.g. "revio-dev-voltac").
// The app's reviews are posted by the account "<slug>[bot]".
func (c *tokenCache) appSlug(ctx context.Context) (string, error) {
	jwt, err := appJWT(c.appID, c.key, c.now())
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(c.baseURL, "/")+"/app", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("get app: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("get app: GitHub replied %s", resp.Status)
	}
	var body struct {
		Slug string `json:"slug"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.Slug == "" {
		return "", fmt.Errorf("get app: no slug in reply")
	}
	return body.Slug, nil
}
