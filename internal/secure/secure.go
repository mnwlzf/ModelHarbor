// Package secure 负责主密钥、AES-GCM 凭据加密与随机令牌（NFR-SEC-001/003/004）。
package secure

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const masterKeyFile = "master.key"

// Vault 是进程内唯一的加解密入口。主密钥与数据库分离；密钥错误必须拒绝启动。
type Vault struct {
	aead cipher.AEAD
	key  []byte
	path string
}

func Open(dataDir string) (*Vault, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	path := filepath.Join(dataDir, masterKeyFile)
	var key []byte
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		key = raw
	case errors.Is(err, os.ErrNotExist):
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, fmt.Errorf("generate master key: %w", err)
		}
		if err := os.WriteFile(path, key, 0o600); err != nil {
			return nil, fmt.Errorf("write master key: %w", err)
		}
	default:
		return nil, fmt.Errorf("read master key: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("master key %s is invalid (want 32 bytes, got %d); restore the original key or start with a new data directory", path, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("init cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init gcm: %w", err)
	}
	return &Vault{aead: aead, key: append([]byte(nil), key...), path: path}, nil
}

// Encrypt 输出 base64(nonce || ciphertext)，不写入任何日志。
func (v *Vault) Encrypt(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("nonce: %w", err)
	}
	out := v.aead.Seal(nonce, nonce, []byte(plain), nil)
	return base64.RawStdEncoding.EncodeToString(out), nil
}

func (v *Vault) Decrypt(encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	raw, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("decode ciphertext: %w", err)
	}
	if len(raw) < v.aead.NonceSize() {
		return "", fmt.Errorf("ciphertext too short")
	}
	nonce, body := raw[:v.aead.NonceSize()], raw[v.aead.NonceSize():]
	plain, err := v.aead.Open(nil, nonce, body, nil)
	if err != nil {
		return "", fmt.Errorf("decrypt: wrong master key or corrupted data")
	}
	return string(plain), nil
}

// Hash 用于分发 Key / 凭证索引（SHA-256 十六进制）。
func Hash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// RandomToken 生成带前缀的随机令牌（base64url，无填充）。
func RandomToken(prefix string) (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("random token: %w", err)
	}
	return prefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

// LoadOrCreateAdminToken 实现 NFR-SEC-003：显式令牌至少 24 字符；否则读/生成 admin.token。
func LoadOrCreateAdminToken(dataDir, explicit string) (string, error) {
	if explicit != "" {
		if len([]rune(explicit)) < 24 {
			return "", fmt.Errorf("MODELHARBOR_ADMIN_TOKEN must be at least 24 characters")
		}
		return explicit, nil
	}
	path := filepath.Join(dataDir, "admin.token")
	if raw, err := os.ReadFile(path); err == nil {
		token := strings.TrimSpace(string(raw))
		if len(token) < 24 {
			return "", fmt.Errorf("admin token file %s is invalid", path)
		}
		return token, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read admin token: %w", err)
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate admin token: %w", err)
	}
	token := hex.EncodeToString(buf)
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("write admin token: %w", err)
	}
	return token, nil
}

func ConstantTimeEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// Status 返回不含任何密钥的诊断信息。
func (v *Vault) Status() map[string]any {
	return map[string]any{"masterKeyConfigured": len(v.key) == 32, "path": filepath.Base(v.path)}
}
