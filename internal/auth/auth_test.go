package auth

import (
	"testing"
	"time"
)

func TestRoles(t *testing.T) {
	r, err := ParseRole("Moderator")
	if err != nil || r != Moderator || r.String() != "moderator" {
		t.Fatalf("ParseRole = %v, %v", r, err)
	}
	if !(Owner > Admin && Admin > Moderator && Moderator > Viewer) {
		t.Fatal("role ordering broken")
	}
	if _, err := ParseRole("root"); err == nil {
		t.Fatal("expected error for unknown role")
	}
}

func TestPasswords(t *testing.T) {
	if CheckPasswordPolicy("short") == nil {
		t.Fatal("short password accepted")
	}
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !CheckPassword(h, "correct horse battery") || CheckPassword(h, "wrong password!!") {
		t.Fatal("password check mismatch")
	}
}

func TestTokens(t *testing.T) {
	a, b := NewToken(), NewToken()
	if a == b || len(a) < 40 {
		t.Fatal("tokens not random enough")
	}
	if HashToken(a) == a || HashToken(a) != HashToken(a) {
		t.Fatal("hash not stable or not hashed")
	}
}

func TestLimiter(t *testing.T) {
	clock := time.Unix(1000, 0)
	l := NewLimiter(3, time.Minute, 15*time.Minute)
	l.nowFunc = func() time.Time { return clock }
	for i := 0; i < 2; i++ {
		l.Fail("ip")
	}
	if blocked, _ := l.Blocked("ip"); blocked {
		t.Fatal("blocked too early")
	}
	l.Fail("ip")
	if blocked, left := l.Blocked("ip"); !blocked || left != 15*time.Minute {
		t.Fatalf("expected lockout, got %v %v", blocked, left)
	}
	clock = clock.Add(16 * time.Minute)
	if blocked, _ := l.Blocked("ip"); blocked {
		t.Fatal("lockout did not expire")
	}
	l.Fail("user")
	l.Reset("user")
	if blocked, _ := l.Blocked("user"); blocked {
		t.Fatal("reset did not clear")
	}
}
