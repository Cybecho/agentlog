package store

import (
	"context"
	"crypto/pbkdf2"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
)

func TestPBKDF2MatchesStdlib(t *testing.T) {
	for _, tc := range []struct {
		pw, salt  string
		iter, len int
	}{{"passwd", "salt", 1, 64}, {"password", "NaCl", 80, 32}, {"", "s", 3, 20}, {"long-pass", "0123456789abcdef", 1000, 33}} {
		want, err := pbkdf2.Key(sha256.New, tc.pw, []byte(tc.salt), tc.iter, tc.len)
		if err != nil {
			t.Fatal(err)
		}
		got := pbkdf2SHA256([]byte(tc.pw), []byte(tc.salt), tc.iter, tc.len)
		if string(got) != string(want) {
			t.Fatalf("mismatch for %+v", tc)
		}
	}
}

func TestHashAndVerifyPassword(t *testing.T) {
	h, err := HashPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(h, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" || parts[1] != "210000" || len(parts[2]) != 32 || len(parts[3]) != 64 {
		t.Fatalf("format=%s", h)
	}
	if !VerifyPassword("correct horse", h) || VerifyPassword("wrong", h) {
		t.Fatal("verify mismatch")
	}
	h2, _ := HashPassword("correct horse")
	if h2 == h {
		t.Fatal("salt must be random")
	}
	for _, bad := range []string{"", "plain", "bcrypt$1$aa$bb", "pbkdf2-sha256$0$aa$bb", "pbkdf2-sha256$999999999$aa$bb", "pbkdf2-sha256$1$zz$bb", "pbkdf2-sha256$1$aa$"} {
		if VerifyPassword("x", bad) {
			t.Errorf("malformed hash %q verified", bad)
		}
	}
}

func TestAdminAuthCRUD(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	if _, err := s.GetAdminAuth(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty: %v", err)
	}
	if err := s.DeleteAdminAuth(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete empty: %v", err)
	}
	if err := s.SaveAdminAuth(ctx, AdminAuth{}); err == nil {
		t.Fatal("expected validation error")
	}
	h, _ := HashPassword("pw-12345678")
	if err := s.SaveAdminAuth(ctx, AdminAuth{PasswordHash: h, CookieSecret: "aa"}); err != nil {
		t.Fatal(err)
	}
	a, err := s.GetAdminAuth(ctx)
	if err != nil || a.PasswordHash != h || a.CookieSecret != "aa" || a.UpdatedAt != 1000 {
		t.Fatalf("a=%+v err=%v", a, err)
	}
	if err := s.SaveAdminAuth(ctx, AdminAuth{PasswordHash: h, CookieSecret: "bb", UpdatedAt: 5}); err != nil {
		t.Fatal(err)
	}
	a, _ = s.GetAdminAuth(ctx)
	if a.CookieSecret != "bb" || a.UpdatedAt != 5 {
		t.Fatalf("overwrite a=%+v", a)
	}
	// server settings are unaffected by the admin_auth key
	st, err := s.GetSettings(ctx)
	if err != nil || st.IdleGapMinutes != 15 {
		t.Fatalf("settings=%+v err=%v", st, err)
	}
	if err := s.DeleteAdminAuth(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAdminAuth(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}
