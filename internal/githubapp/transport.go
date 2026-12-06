package githubapp

import (
	"net/http"

	"golang.org/x/time/rate"
)

// The layers every API request passes through, outermost first:
// breaker (stop if GitHub is failing) → limiter (don't send too fast)
// → auth (add the installation token) → the network.

// breakerTransport refuses requests while the breaker is open and tells it
// how each request went. Server errors (5xx) and network failures count as
// failures; normal "no" answers like 404 don't.
type breakerTransport struct {
	breaker *breaker
	next    http.RoundTripper
}

func (t *breakerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !t.breaker.Allow() {
		return nil, ErrCircuitOpen
	}
	resp, err := t.next.RoundTrip(req)
	t.breaker.Record(err == nil && resp.StatusCode < 500)
	return resp, err
}

// limitTransport waits so one installation never sends faster than its limiter allows.
type limitTransport struct {
	limiter *rate.Limiter
	next    http.RoundTripper
}

func (t *limitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.limiter.Wait(req.Context()); err != nil {
		return nil, err
	}
	return t.next.RoundTrip(req)
}

// authTransport adds the installation's access token to each request. If
// GitHub rejects the token, it's dropped so the next request gets a new one.
type authTransport struct {
	tokens         *tokenCache
	installationID int64
	next           http.RoundTripper
}

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	token, err := t.tokens.Token(req.Context(), t.installationID)
	if err != nil {
		return nil, err
	}
	// Requests passed to a RoundTripper must not be changed, so send a copy.
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := t.next.RoundTrip(req)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		t.tokens.Forget(t.installationID)
	}
	return resp, err
}
