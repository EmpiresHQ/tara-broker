package tara

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
)

const (
	agentTokenPrefix = "tb_"
	agentTokenLength = 46 // "tb_" and 43 base64 characters of 32 bytes
)

// TestNewAgentTokenFormat asserts the shape of the token and that the hash
// returned with it belongs to it. The token itself is never printed.
func TestNewAgentTokenFormat(t *testing.T) {
	token, hash, err := NewAgentToken()
	if err != nil {
		t.Fatalf("NewAgentToken returned an error: %v", err)
	}
	if len(token) != agentTokenLength {
		t.Fatalf("len(token) = %d, want %d", len(token), agentTokenLength)
	}
	if !strings.HasPrefix(token, agentTokenPrefix) {
		t.Fatalf("token does not start with %q", agentTokenPrefix)
	}
	raw, err := base64.RawURLEncoding.DecodeString(token[len(agentTokenPrefix):])
	if err != nil {
		t.Fatalf("the part of the token after the prefix is not base64 raw url: %v", err)
	}
	if len(raw) != 32 {
		t.Errorf("len(token without prefix) = %d bytes, want 32", len(raw))
	}
	if want := HashAgentToken(token); !bytes.Equal(hash, want) {
		t.Errorf("the hash returned by NewAgentToken is not HashAgentToken of the token")
	}
}

func TestNewAgentTokensDiffer(t *testing.T) {
	seen := make(map[string]bool, 8)
	for i := 0; i < 8; i++ {
		token, _, err := NewAgentToken()
		if err != nil {
			t.Fatalf("NewAgentToken returned an error: %v", err)
		}
		if seen[token] {
			t.Fatalf("token %d of 8 repeats an earlier token", i+1)
		}
		seen[token] = true
	}
}

// TestHashAgentTokenIsSHA256 asserts the exact digest, not merely that some
// bytes came back. Hashes are not printed: a test log is no place for one.
func TestHashAgentTokenIsSHA256(t *testing.T) {
	tokens := []string{
		"tb_" + strings.Repeat("A", 43),
		"tb_" + strings.Repeat("0123456789", 4) + "abc",
	}
	for _, token := range tokens {
		want := sha256.Sum256([]byte(token))
		if got := HashAgentToken(token); !bytes.Equal(got, want[:]) {
			t.Errorf("HashAgentToken of a %d byte token is not sha256.Sum256 of the string", len(token))
		}
	}
}
