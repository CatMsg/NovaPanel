package security

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
)

// NewCSPNonce returns a per-response nonce suitable for an inline script CSP.
func NewCSPNonce() (string, error) {
	var value [24]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("generate CSP nonce: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(value[:]), nil
}
