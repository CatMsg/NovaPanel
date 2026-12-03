package security

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"strings"
)

const (
	apiTokenHashPrefix = "$novapanel$sha256$"
	maxAPITokenBytes   = 4096
)

// HashAPIToken returns a versioned, one-way representation for a random API
// bearer token. The raw token must only be returned to the creator once.
func HashAPIToken(token string) string {
	digest := sha256.Sum256([]byte(token))
	return apiTokenHashPrefix + hex.EncodeToString(digest[:])
}

// IsHashedAPIToken distinguishes a complete supported digest from legacy
// plaintext token values during the startup migration.
func IsHashedAPIToken(stored string) bool {
	if !strings.HasPrefix(stored, apiTokenHashPrefix) {
		return false
	}
	digest, err := hex.DecodeString(strings.TrimPrefix(stored, apiTokenHashPrefix))
	return err == nil && len(digest) == sha256.Size
}

// VerifyAPIToken accepts both migrated digests and legacy plaintext values so
// old API clients keep working while their stored secrets are upgraded.
func VerifyAPIToken(stored, candidate string) bool {
	if strings.TrimSpace(stored) == "" || strings.TrimSpace(candidate) == "" || len(candidate) > maxAPITokenBytes {
		return false
	}
	if strings.HasPrefix(stored, apiTokenHashPrefix) {
		if !IsHashedAPIToken(stored) {
			return false
		}
		expected, _ := hex.DecodeString(strings.TrimPrefix(stored, apiTokenHashPrefix))
		actual := sha256.Sum256([]byte(candidate))
		return subtle.ConstantTimeCompare(expected, actual[:]) == 1
	}
	return subtle.ConstantTimeCompare([]byte(stored), []byte(candidate)) == 1
}
