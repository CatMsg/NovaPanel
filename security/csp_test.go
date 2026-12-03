package security

import (
	"encoding/base64"
	"testing"
)

func TestNewCSPNonceIsRandomAndHas192Bits(t *testing.T) {
	first, err := NewCSPNonce()
	if err != nil {
		t.Fatalf("generate first nonce: %v", err)
	}
	second, err := NewCSPNonce()
	if err != nil {
		t.Fatalf("generate second nonce: %v", err)
	}
	if first == second {
		t.Fatal("successive CSP nonces were reused")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(first)
	if err != nil || len(decoded) != 24 {
		t.Fatalf("nonce does not encode 192 random bits: len=%d err=%v", len(decoded), err)
	}
}
