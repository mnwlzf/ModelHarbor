package secure

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
)

type Vault struct{ aead cipher.AEAD }

func New(key []byte) (*Vault, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("master key must be 32 bytes")
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	a, err := cipher.NewGCM(b)
	if err != nil {
		return nil, err
	}
	return &Vault{aead: a}, nil
}

func (v *Vault) Seal(plain, context string) (string, error) {
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return "v1:" + base64.RawStdEncoding.EncodeToString(v.aead.Seal(nonce, nonce, []byte(plain), []byte(context))), nil
}

func (v *Vault) Open(encoded, context string) (string, error) {
	if len(encoded) < 3 || encoded[:3] != "v1:" {
		return "", fmt.Errorf("unsupported encrypted credential")
	}
	b, err := base64.RawStdEncoding.DecodeString(encoded[3:])
	if err != nil || len(b) < v.aead.NonceSize() {
		return "", fmt.Errorf("invalid encrypted credential")
	}
	n := v.aead.NonceSize()
	p, err := v.aead.Open(nil, b[:n], b[n:], []byte(context))
	if err != nil {
		return "", fmt.Errorf("cannot decrypt credential: master key mismatch or damaged data")
	}
	return string(p), nil
}

func Token(prefix string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// ClientKeyPrefix is the visible prefix of a distributed client key. Other
// gateways (sub2api, new-api) hand out `sk-` keys, and some clients validate
// that shape before they send a request, so this is a compatibility surface
// rather than a cosmetic choice.
const ClientKeyPrefix = "sk-"

// ClientKey issues a key for a downstream tool: the standard `sk-` prefix plus
// 32 random bytes rendered as hex, the same shape sub2api issues. Hex keeps the
// value inside [0-9a-f] so a client that splits or escapes on base64/URL
// punctuation cannot corrupt it.
func ClientKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return ClientKeyPrefix + hex.EncodeToString(b), nil
}
func Hash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// LoadOrCreate refuses to replace a lost key when an existing database is present.
func LoadOrCreate(path string, allowCreate bool) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		key, e := base64.StdEncoding.DecodeString(string(b))
		if e != nil || len(key) != 32 {
			return nil, fmt.Errorf("invalid master key file")
		}
		return key, nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	if !allowCreate {
		return nil, fmt.Errorf("master key missing for existing database; restore master.key before starting")
	}
	key := make([]byte, 32)
	if _, err = rand.Read(key); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	_, err = f.WriteString(base64.StdEncoding.EncodeToString(key))
	closeErr := f.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return key, nil
}
