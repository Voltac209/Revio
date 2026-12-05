package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
)

// sign makes the signature header GitHub would send for this body.
func sign(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifySignature(t *testing.T) {
	const secret = "s3cret"
	const body = `{"action":"opened"}`

	tests := []struct {
		name    string
		body    string
		header  string
		wantErr error // nil = should pass
	}{
		{name: "valid", body: body, header: sign(secret, body)},
		{name: "empty body, valid signature", body: "", header: sign(secret, "")},
		{name: "missing header", body: body, header: "", wantErr: ErrMissingSignature},
		{name: "wrong secret", body: body, header: sign("other", body), wantErr: ErrInvalidSignature},
		{name: "body changed after signing", body: body + " ", header: sign(secret, body), wantErr: ErrInvalidSignature},
		{name: "no sha256= prefix", body: body, header: sign(secret, body)[len("sha256="):], wantErr: ErrInvalidSignature},
		{name: "old sha1 header format", body: body, header: "sha1=abcdef", wantErr: ErrInvalidSignature},
		{name: "not hex", body: body, header: "sha256=zzzz", wantErr: ErrInvalidSignature},
		{name: "truncated signature", body: body, header: sign(secret, body)[:20], wantErr: ErrInvalidSignature},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := VerifySignature([]byte(secret), []byte(tt.body), tt.header)
			if tt.wantErr == nil && err != nil {
				t.Fatalf("want no error, got %v", err)
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Fatalf("want %v, got %v", tt.wantErr, err)
			}
		})
	}
}
