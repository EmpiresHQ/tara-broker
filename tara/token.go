package tara

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
)

const (
	// tokenPrefix marks an agent token so that a leaked one is
	// recognisable.
	tokenPrefix = "tb_"
	// tokenRandomBytes is the amount of randomness in one token.
	tokenRandomBytes = 32
)

// NewAgentToken returns a new agent token and its hash. The token is shown to
// the owner once; the hash is what the store keeps.
func NewAgentToken() (token string, hash []byte, err error) {
	raw := make([]byte, tokenRandomBytes)
	if _, err = rand.Read(raw); err != nil {
		return "", nil, err
	}
	token = tokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	return token, HashAgentToken(token), nil
}

// HashAgentToken returns the SHA-256 of the token string, as the store keeps
// it.
func HashAgentToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
