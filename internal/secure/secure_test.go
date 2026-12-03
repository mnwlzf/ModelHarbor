package secure

import (
	"bytes"
	"path/filepath"
	"testing"
)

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
