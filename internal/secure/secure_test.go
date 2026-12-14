// Package secure 的单元测试：AES-GCM 往返、主密钥错误拒绝、哈希稳定性、
// 随机令牌前缀与管理员令牌文件（NFR-SEC-001/003/004）。
package secure

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEncryptDecryptRoundTrip(t *testing.T) {
	vault, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open 失败：%v", err)
	}
	for _, plain := range []string{"sk-upstream-secret", "中文凭据不应该是问题", "with\nnewline"} {
		cipherText, err := vault.Encrypt(plain)
		if err != nil {
			t.Fatalf("Encrypt(%q) 失败：%v", plain, err)
		}
		if cipherText == plain {
			t.Errorf("密文与明文相同：%q", plain)
		}
		got, err := vault.Decrypt(cipherText)
		if err != nil {
			t.Fatalf("Decrypt 失败：%v", err)
		}
		if got != plain {
			t.Errorf("往返结果 = %q，期望 %q", got, plain)
		}
	}
	// 空字符串不加密，保持空值可空语义。
	if enc, err := vault.Encrypt(""); err != nil || enc != "" {
		t.Errorf("Encrypt(\"\") = %q, %v；期望空值无错误", enc, err)
	}
	if dec, err := vault.Decrypt(""); err != nil || dec != "" {
		t.Errorf("Decrypt(\"\") = %q, %v；期望空值无错误", dec, err)
	}
	// 同一明文两次加密必须产生不同密文（随机 nonce）。
	first, _ := vault.Encrypt("same")
	second, _ := vault.Encrypt("same")
	if first == second {
		t.Error("两次加密结果相同，nonce 可能未随机化")
	}
}

func TestDecryptWithWrongMasterKeyFails(t *testing.T) {
	vaultA, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open A 失败：%v", err)
	}
	vaultB, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open B 失败：%v", err)
	}
	cipherText, err := vaultA.Encrypt("sk-plain")
	if err != nil {
		t.Fatalf("Encrypt 失败：%v", err)
	}
	if _, err := vaultB.Decrypt(cipherText); err == nil {
		t.Fatal("用不同主密钥解密应失败（NFR-SEC-001）")
	}
}

func TestOpenRejectsCorruptedMasterKey(t *testing.T) {
	dir := t.TempDir()
	// 16 字节主密钥非法，必须拒绝启动而不是自动重建（NFR-SEC-001）。
	if err := os.WriteFile(filepath.Join(dir, masterKeyFile), make([]byte, 16), 0o600); err != nil {
		t.Fatalf("写入测试主密钥失败：%v", err)
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("非法长度的主密钥应拒绝启动")
	} else if !strings.Contains(err.Error(), "master key") {
		t.Errorf("错误信息应说明主密钥非法：%v", err)
	}
}

func TestOpenPersistsMasterKey(t *testing.T) {
	dir := t.TempDir()
	first, err := Open(dir)
	if err != nil {
		t.Fatalf("首次 Open 失败：%v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, masterKeyFile))
	if err != nil {
		t.Fatalf("读取主密钥文件失败：%v", err)
	}
	if len(raw) != 32 {
		t.Fatalf("主密钥长度 = %d，期望 32", len(raw))
	}
	second, err := Open(dir)
	if err != nil {
		t.Fatalf("再次 Open 失败：%v", err)
	}
	cipherText, err := first.Encrypt("persisted")
	if err != nil {
		t.Fatalf("Encrypt 失败：%v", err)
	}
	if plain, err := second.Decrypt(cipherText); err != nil || plain != "persisted" {
		t.Fatalf("同一主密钥跨实例解密失败：%q, %v", plain, err)
	}
	if status := first.Status(); status["masterKeyConfigured"] != true {
		t.Errorf("Status = %v，期望 masterKeyConfigured=true", status)
	}
}

func TestHashIsStableSHA256Hex(t *testing.T) {
	a := Hash("mh-key-abc")
	b := Hash("mh-key-abc")
	if a != b {
		t.Error("同一输入的哈希不稳定")
	}
	if len(a) != 64 {
		t.Errorf("哈希长度 = %d，期望 64（SHA-256 十六进制）", len(a))
	}
	if _, err := hex.DecodeString(a); err != nil {
		t.Errorf("哈希不是合法十六进制：%v", err)
	}
	if Hash("mh-key-abc") == Hash("mh-key-abd") {
		t.Error("不同输入的哈希不应相同")
	}
	if Hash("mh-key-abc") == "mh-key-abc" {
		t.Error("Hash 不应返回明文")
	}
}

func TestRandomTokenPrefix(t *testing.T) {
	token, err := RandomToken("mh-")
	if err != nil {
		t.Fatalf("RandomToken 失败：%v", err)
	}
	if !strings.HasPrefix(token, "mh-") {
		t.Errorf("令牌 %q 缺少前缀 mh-", token)
	}
	other, err := RandomToken("mh-")
	if err != nil {
		t.Fatalf("RandomToken 失败：%v", err)
	}
	if token == other {
		t.Error("两次生成的令牌相同")
	}
	bare, err := RandomToken("")
	if err != nil {
		t.Fatalf("RandomToken 失败：%v", err)
	}
	if strings.HasPrefix(bare, "mh-") {
		t.Errorf("空前缀令牌不应带前缀：%q", bare)
	}
}

func TestConstantTimeEqual(t *testing.T) {
	if !ConstantTimeEqual("token", "token") {
		t.Error("相同字符串应相等")
	}
	if ConstantTimeEqual("token", "toke") {
		t.Error("不同长度不应相等")
	}
	if ConstantTimeEqual("token", "tokem") {
		t.Error("不同内容不应相等")
	}
	if ConstantTimeEqual("", "token") {
		t.Error("空值与非空值不应相等")
	}
	if ConstantTimeEqual("token", "") {
		t.Error("非空值与空值不应相等")
	}
}

// NFR-SEC-003：未显式设置时生成并落盘 admin.token；显式令牌至少 24 字符。
func TestLoadOrCreateAdminToken(t *testing.T) {
	dir := t.TempDir()
	token, err := LoadOrCreateAdminToken(dir, "")
	if err != nil {
		t.Fatalf("生成管理员令牌失败：%v", err)
	}
	if len(token) < 24 {
		t.Fatalf("生成的令牌长度 = %d，期望至少 24", len(token))
	}
	if _, err := hex.DecodeString(token); err != nil {
		t.Errorf("生成的令牌应为 hex：%v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "admin.token"))
	if err != nil {
		t.Fatalf("读取 admin.token 失败：%v", err)
	}
	if strings.TrimSpace(string(raw)) != token {
		t.Errorf("admin.token 内容与返回值不一致")
	}

	again, err := LoadOrCreateAdminToken(dir, "")
	if err != nil {
		t.Fatalf("再次读取管理员令牌失败：%v", err)
	}
	if again != token {
		t.Error("再次调用应复用已有令牌，而不是重新生成")
	}

	explicit := strings.Repeat("a", 24)
	got, err := LoadOrCreateAdminToken(dir, explicit)
	if err != nil {
		t.Fatalf("24 字符显式令牌应被接受：%v", err)
	}
	if got != explicit {
		t.Errorf("显式令牌 = %q，期望 %q", got, explicit)
	}

	if _, err := LoadOrCreateAdminToken(dir, strings.Repeat("a", 23)); err == nil {
		t.Fatal("23 字符显式令牌应被拒绝")
	}

	shortDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(shortDir, "admin.token"), []byte("short\n"), 0o600); err != nil {
		t.Fatalf("写入测试令牌文件失败：%v", err)
	}
	if _, err := LoadOrCreateAdminToken(shortDir, ""); err == nil {
		t.Fatal("过短的 admin.token 文件应被拒绝")
	}
}
