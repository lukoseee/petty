package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"unicloud/internal/db/dbq"
	"unicloud/internal/testdb"
)

func TestPasswordHashRoundTrip(t *testing.T) {
	h, err := HashPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$") {
		t.Fatalf("unexpected hash format: %s", h)
	}
	if ok, err := VerifyPassword(h, "correct horse"); err != nil || !ok {
		t.Fatalf("verify correct password: ok=%v err=%v", ok, err)
	}
	if ok, _ := VerifyPassword(h, "wrong horse"); ok {
		t.Fatal("wrong password verified")
	}
	h2, _ := HashPassword("correct horse")
	if h == h2 {
		t.Fatal("hashes should be salted")
	}
	if _, err := VerifyPassword("$bcrypt$nope", "x"); err == nil {
		t.Fatal("expected error for malformed hash")
	}
}

func TestSignerRoundTripTamperAndExpiry(t *testing.T) {
	s := NewSigner([]byte("0123456789abcdef0123456789abcdef"))
	type payload struct{ UID string }
	tok, err := s.Sign(payload{UID: "u1"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var got payload
	if err := s.Verify(tok, &got); err != nil || got.UID != "u1" {
		t.Fatalf("verify: %v %+v", err, got)
	}

	tampered := "x" + tok[1:]
	if err := s.Verify(tampered, &got); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("tampered token accepted: %v", err)
	}
	other := NewSigner([]byte("another-key-another-key-another!!"))
	if err := other.Verify(tok, &got); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("token verified with wrong key: %v", err)
	}

	s.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if err := s.Verify(tok, &got); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("expired token accepted: %v", err)
	}
}

func TestServiceRegisterLoginLogout(t *testing.T) {
	pool := testdb.New(t)
	svc, err := NewService(dbq.New(pool), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if _, _, err := svc.Register(ctx, "not-an-email", "longenough"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bad email: %v", err)
	}
	if _, _, err := svc.Register(ctx, "a@example.com", "short"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("short password: %v", err)
	}

	u, sess, err := svc.Register(ctx, "Alice@Example.com", "longenough")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Register(ctx, "alice@example.com", "longenough"); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("duplicate (case-insensitive) email: %v", err)
	}

	got, err := svc.Authenticate(ctx, sess.Token)
	if err != nil || got.ID != u.ID {
		t.Fatalf("authenticate: %v", err)
	}

	if _, _, err := svc.Login(ctx, "alice@example.com", "wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, _, err := svc.Login(ctx, "nobody@example.com", "longenough"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("unknown email: %v", err)
	}
	_, sess2, err := svc.Login(ctx, "ALICE@example.com", "longenough")
	if err != nil {
		t.Fatal(err)
	}

	if err := svc.Logout(ctx, sess2.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, sess2.Token); !errors.Is(err, ErrNoSession) {
		t.Fatalf("session should be gone after logout: %v", err)
	}
	if _, err := svc.Authenticate(ctx, sess.Token); err != nil {
		t.Fatalf("other session should survive: %v", err)
	}

	// Expired sessions are rejected and purged.
	svc.now = func() time.Time { return time.Now().Add(-2 * time.Hour) }
	_, old, err := svc.Login(ctx, "alice@example.com", "longenough")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, old.Token); !errors.Is(err, ErrNoSession) {
		t.Fatalf("expired session accepted: %v", err)
	}
	if n, err := svc.PurgeExpired(ctx); err != nil || n != 1 {
		t.Fatalf("purge: n=%d err=%v", n, err)
	}
}
