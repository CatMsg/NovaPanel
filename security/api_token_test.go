package security

import (
	"strings"
	"testing"
)

func TestAPITokenHashVerificationAndLegacyCompatibility(t *testing.T) {
	secret := "a-high-entropy-api-token"
	hashed := HashAPIToken(secret)
	if hashed == secret || !IsHashedAPIToken(hashed) {
		t.Fatalf("HashAPIToken returned an invalid digest: %q", hashed)
	}
	if !VerifyAPIToken(hashed, secret) {
		t.Fatal("hashed API token did not verify")
	}
	if VerifyAPIToken(hashed, "wrong-token") {
		t.Fatal("wrong candidate matched a hashed API token")
	}
	if !VerifyAPIToken(secret, secret) {
		t.Fatal("legacy plaintext API token stopped verifying")
	}
	if VerifyAPIToken(secret, "wrong-token") {
		t.Fatal("wrong candidate matched a legacy API token")
	}
}

func TestMalformedAPITokenHashFailsClosed(t *testing.T) {
	malformed := apiTokenHashPrefix + strings.Repeat("z", 64)
	if IsHashedAPIToken(malformed) {
		t.Fatal("malformed digest was accepted as a valid hash")
	}
	if VerifyAPIToken(malformed, strings.TrimPrefix(malformed, apiTokenHashPrefix)) {
		t.Fatal("malformed digest was treated as a legacy plaintext token")
	}
}

func TestVerifyAPITokenRejectsOversizedCandidate(t *testing.T) {
	if VerifyAPIToken("stored", strings.Repeat("x", maxAPITokenBytes+1)) {
		t.Fatal("oversized API token candidate was accepted")
	}
}
