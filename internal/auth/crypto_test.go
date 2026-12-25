package auth

import (
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
)

func TestPasswordHash(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Errorf("unexpected hash format %q", h)
	}
	if ok, err := VerifyPassword("correct horse battery", h); !ok || err != nil {
		t.Errorf("right password rejected: %v", err)
	}
	if ok, _ := VerifyPassword("wrong horse battery", h); ok {
		t.Error("wrong password accepted")
	}
	h2, _ := HashPassword("correct horse battery")
	if h == h2 {
		t.Error("two hashes of the same password are equal; salt not random")
	}
}

func TestTOTP(t *testing.T) {
	key, err := NewTOTPKey()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_015, 0)
	code, _ := totp.GenerateCodeCustom(key.Secret(), now, totpOpts)

	step, ok := CheckTOTP(key.Secret(), code, now, 0)
	if !ok || step != now.Unix()/30 {
		t.Fatalf("current code rejected (step %d, ok %v)", step, ok)
	}
	if _, ok := CheckTOTP(key.Secret(), code, now, step); ok {
		t.Error("code accepted twice")
	}
	if _, ok := CheckTOTP(key.Secret(), code, now.Add(30*time.Second), 0); !ok {
		t.Error("code from the previous step rejected")
	}
	if _, ok := CheckTOTP(key.Secret(), code, now.Add(90*time.Second), 0); ok {
		t.Error("code three steps old accepted")
	}
	if _, ok := CheckTOTP(key.Secret(), "12345", now, 0); ok {
		t.Error("short code accepted")
	}
	if rebuilt, err := TOTPKeyFromSecret(key.Secret()); err != nil || rebuilt.Secret() != key.Secret() {
		t.Errorf("rebuilding key from secret: %v", err)
	}
	if png, err := QRCodePNG(key); err != nil || len(png) < 100 {
		t.Errorf("QR code: %v", err)
	}
}

func TestRecoveryCodes(t *testing.T) {
	codes, err := NewRecoveryCodes(10)
	if err != nil || len(codes) != 10 {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range codes {
		if len(c) != 19 || strings.Count(c, "-") != 3 {
			t.Errorf("bad code format %q", c)
		}
		if seen[c] {
			t.Errorf("duplicate code %q", c)
		}
		seen[c] = true
	}
	c := codes[0]
	if HashRecoveryCode(c) != HashRecoveryCode(strings.ToUpper(strings.ReplaceAll(c, "-", " "))) {
		t.Error("normalization: case and separators should not matter")
	}
}
