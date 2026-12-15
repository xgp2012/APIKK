package security

import (
	"bytes"
	"strings"
	"testing"
)

func TestHashPasswordRoundTrip(t *testing.T) {
	hash, err := HashPassword("Admin@12345")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=65536,t=3,p=4$") {
		t.Fatalf("哈希格式不符合 PHC 约定: %s", hash)
	}
	if !VerifyPassword(hash, "Admin@12345") {
		t.Fatal("正确密码应校验通过")
	}
	if VerifyPassword(hash, "Admin@1234") {
		t.Fatal("错误密码不应通过")
	}
	if VerifyPassword("not-a-hash", "x") {
		t.Fatal("非法哈希应返回 false")
	}
}

func TestHashPasswordUniqueSalt(t *testing.T) {
	h1, _ := HashPassword("same-password")
	h2, _ := HashPassword("same-password")
	if h1 == h2 {
		t.Fatal("相同密码两次哈希不应相同（salt 必须随机）")
	}
}

func TestAPIKeyFormat(t *testing.T) {
	plain, prefix, hash, err := NewAPIKey("pepper-32-bytes-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plain, "sk-") {
		t.Fatalf("key 应以 sk- 开头: %q", plain)
	}
	if len(plain) != 3+40 {
		t.Fatalf("key 长度应为 43（sk- + 40），实际 %d", len(plain))
	}
	if prefix != plain[:3+KeyPrefixLen] {
		t.Fatalf("前缀不匹配: %q vs %q", prefix, plain[:3+KeyPrefixLen])
	}
	if len(hash) != 64 {
		t.Fatalf("哈希应为 64 位十六进制，实际 %d", len(hash))
	}
	if HashAPIKey("pepper-32-bytes-0123456789abcdef", plain) != hash {
		t.Fatal("同一 pepper+key 的哈希应可重现")
	}
	if HashAPIKey("other-pepper-32-bytes-abcdefghij", plain) == hash {
		t.Fatal("不同 pepper 必须产生不同哈希")
	}
}

func TestInviteCodeAndRandomToken(t *testing.T) {
	c, err := InviteCode()
	if err != nil {
		t.Fatal(err)
	}
	if len(c) != 8 {
		t.Fatalf("邀请码应为 8 位，实际 %q", c)
	}
	for _, ch := range c {
		if strings.ContainsRune("ilo01", ch) {
			t.Fatalf("邀请码不应含易混字符: %q", c)
		}
	}
	tok, err := RandomToken(32)
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) < 40 {
		t.Fatalf("32 字节 base64url 应 >= 40 字符，实际 %d", len(tok))
	}
}

func TestAESGCM(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	c, err := NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte("sk-upstream-secret-key")
	sealed, err := c.Encrypt(plain)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, plain) {
		t.Fatal("密文中不应出现明文")
	}
	got, err := c.Decrypt(sealed)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("解密结果不一致: %q", got)
	}
	// 篡改一个字节必须失败
	sealed[len(sealed)-1] ^= 0xFF
	if _, err := c.Decrypt(sealed); err == nil {
		t.Fatal("密文被篡改时应解密失败")
	}
}

func TestNewCipherRejectsBadKeyLen(t *testing.T) {
	if _, err := NewCipher([]byte("short")); err == nil {
		t.Fatal("非 32 字节密钥应报错")
	}
}

func TestLoadKeyFileRejectsWrongLength(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/master.key"
	if err := writeTestFile(path, []byte("too-short")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadKeyFile(path); err == nil {
		t.Fatal("长度不足的密钥文件应报错（fail-closed）")
	}
	if err := writeTestFile(path, bytes.Repeat([]byte{'k'}, 32)); err != nil {
		t.Fatal(err)
	}
	key, err := LoadKeyFile(path)
	if err != nil {
		t.Fatalf("合法密钥文件应通过: %v", err)
	}
	if len(key) != 32 {
		t.Fatalf("读取密钥长度错误: %d", len(key))
	}
}
