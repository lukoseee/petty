package auth

import (
	"errors"
	"testing"
	"time"
)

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
