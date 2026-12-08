package secure

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// A distributed client key must look like the keys other gateways hand out:
// `sk-` followed by lowercase hex only, so a client that trims, splits or
// escapes on base64/URL punctuation cannot corrupt it, and two issuances never
// collide.
func TestClientKeyUsesStandardSkShape(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 64; i++ {
		key, err := ClientKey()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(key, ClientKeyPrefix) {
			t.Fatalf("key %q does not carry the standard prefix", key)
		}
		if len(key) != len(ClientKeyPrefix)+64 {
			t.Fatalf("key %q is not 32 bytes of hex behind the prefix", key)
		}
		for _, r := range key[len(ClientKeyPrefix):] {
			if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
				t.Fatalf("key %q contains a non-hex rune %q", key, r)
			}
		}
		if seen[key] {
			t.Fatalf("client key %q was issued twice", key)
		}
		seen[key] = true
	}
}

func TestCredentialEncryptionBindsContext(t *testing.T) {
	v, _ := New(bytes.Repeat([]byte{1}, 32))
	sealed, err := v.Seal("upstream-secret", "site:1")
	if err != nil {
		t.Fatal(err)
	}
	if p, err := v.Open(sealed, "site:1"); err != nil || p != "upstream-secret" {
		t.Fatalf("round trip: %q %v", p, err)
	}
	if _, err := v.Open(sealed, "site:2"); err == nil {
		t.Fatal("credential must not decrypt in another context")
	}
	other, _ := New(bytes.Repeat([]byte{2}, 32))
	if _, err := other.Open(sealed, "site:1"); err == nil {
		t.Fatal("wrong key accepted")
	}
}

func TestLostKeyIsNotRecreated(t *testing.T) {
	p := filepath.Join(t.TempDir(), "master.key")
	if _, err := LoadOrCreate(p, false); err == nil {
		t.Fatal("must refuse missing master key")
	}
	a, err := LoadOrCreate(p, true)
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadOrCreate(p, false)
	if err != nil || !bytes.Equal(a, b) {
		t.Fatal("key must persist")
	}
}
