package auth

import (
	"strings"
	"testing"
	"time"
)

func TestPassword(t *testing.T) {
	h, err := HashPassword("korrekt hästbatteri")
	if err != nil || !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("%q %v", h, err)
	}
	if ok, err := CheckPassword(h, "korrekt hästbatteri"); !ok || err != nil {
		t.Fatal("right password rejected", err)
	}
	if ok, _ := CheckPassword(h, "fel lösenord!"); ok {
		t.Fatal("wrong password accepted")
	}
	if h2, _ := HashPassword("korrekt hästbatteri"); h2 == h {
		t.Fatal("same salt twice")
	}
	if _, err := HashPassword("kort"); err == nil {
		t.Fatal("short password accepted")
	}
	if _, err := CheckPassword("trasig", "x"); err == nil {
		t.Fatal("bad hash accepted")
	}
}

func TestSessionToken(t *testing.T) {
	a, ha, _ := NewSessionToken()
	b, _, _ := NewSessionToken()
	if !strings.HasPrefix(a, "st_") || a == b || ha != HashKey(a) {
		t.Fatal(a, b)
	}
}

func TestLoginLimiter(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	l := NewLoginLimiter(3, 15*time.Minute)
	l.now = func() time.Time { return now }
	for range 3 {
		if ok, _ := l.Allowed("ip", "mail"); !ok {
			t.Fatal("blocked too early")
		}
		l.Fail("ip", "mail")
	}
	if ok, wait := l.Allowed("ip", "mail"); ok || wait != 15*time.Minute {
		t.Fatalf("not blocked: %v %v", ok, wait)
	}
	if ok, _ := l.Allowed("other-ip", "other-mail"); !ok {
		t.Fatal("other keys blocked")
	}
	now = now.Add(15 * time.Minute)
	if ok, _ := l.Allowed("ip", "mail"); !ok {
		t.Fatal("still blocked after window")
	}
	l.Fail("ip")
	l.Reset("ip")
	if len(l.failures["ip"]) != 0 {
		t.Fatal("reset did not clear")
	}
}
