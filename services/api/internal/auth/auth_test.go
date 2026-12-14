package auth

import (
	"strings"
	"testing"
)

func TestHashAndVerifyPassword(t *testing.T) {
	hash, err := HashPassword("s3cret-pass")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if !strings.HasPrefix(hash, "argon2id$") {
		t.Fatalf("unexpected hash format: %s", hash)
	}
	if !VerifyPassword(hash, "s3cret-pass") {
		t.Fatal("password should verify")
	}
	if VerifyPassword(hash, "wrong") {
		t.Fatal("wrong password must not verify")
	}
	if VerifyPassword("garbage", "s3cret-pass") {
		t.Fatal("garbage hash must not verify")
	}
}

func TestHandleValidation(t *testing.T) {
	if err := ValidateHandle("lena"); err != nil {
		t.Fatalf("valid handle: %v", err)
	}
	if err := ValidateHandle("denis.27"); err != nil {
		t.Fatalf("valid handle: %v", err)
	}
	for _, bad := range []string{"ab", "-denis", "Де", "has space", "a/b/c", ""} {
		if err := ValidateHandle(bad); err == nil {
			t.Fatalf("handle %q should be rejected", bad)
		}
	}
	if NormalizeHandle("  Lena ") != "lena" {
		t.Fatal("normalize failed")
	}
	if err := ValidatePassword("12345"); err == nil {
		t.Fatal("short password must fail")
	}
	if err := ValidatePassword("123456"); err != nil {
		t.Fatalf("valid password: %v", err)
	}
}

func TestToken(t *testing.T) {
	tok, hash, err := NewToken()
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	if tok == "" || hash != HashToken(tok) || len(hash) != 64 {
		t.Fatalf("unexpected token/hash: %q %q", tok, hash)
	}
	tok2, _, _ := NewToken()
	if tok == tok2 {
		t.Fatal("tokens must be unique")
	}
}
