// Package webhook checks and reads the webhook calls GitHub sends to Revio.
package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

var (
	// ErrMissingSignature means the request had no signature header.
	ErrMissingSignature = errors.New("missing signature")
	// ErrInvalidSignature means the signature is malformed or doesn't match.
	ErrInvalidSignature = errors.New("invalid signature")
)

// VerifySignature checks that a webhook really came from GitHub.
// GitHub signs the body with our shared secret and sends the result in the
// X-Hub-Signature-256 header as "sha256=<hex>". We sign the body the same
// way and check the two match.
func VerifySignature(secret, body []byte, header string) error {
	if header == "" {
		return ErrMissingSignature
	}
	hexSig, ok := strings.CutPrefix(header, "sha256=")
	if !ok {
		return ErrInvalidSignature
	}
	got, err := hex.DecodeString(hexSig)
	if err != nil {
		return ErrInvalidSignature
	}

	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	want := mac.Sum(nil)

	// hmac.Equal takes the same time whether the signatures differ early or
	// late, so an attacker can't guess the signature by timing our replies.
	if !hmac.Equal(got, want) {
		return ErrInvalidSignature
	}
	return nil
}
