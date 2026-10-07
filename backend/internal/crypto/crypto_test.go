package crypto

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
)

func newKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, KeySize)
	if _, err := rand.Read(k); err != nil {
		t.Fatal(err)
	}
	return k
}

func TestSealOpenRoundTrip(t *testing.T) {
	box, err := NewBox(newKey(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, pt := range [][]byte{[]byte("refresh-token-123"), {}, bytes.Repeat([]byte{0xff}, 4096)} {
		ct, err := box.Seal(pt, []byte("user-1"))
		if err != nil {
			t.Fatal(err)
		}
		if len(pt) > 0 && bytes.Contains(ct, pt) {
			t.Fatal("ciphertext contains plaintext")
		}
		got, err := box.Open(ct, []byte("user-1"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, pt) {
			t.Fatalf("round trip mismatch: %q != %q", got, pt)
		}
	}
}

func TestSealIsNonDeterministic(t *testing.T) {
	box, _ := NewBox(newKey(t))
	a, _ := box.Seal([]byte("same"), nil)
	b, _ := box.Seal([]byte("same"), nil)
	if bytes.Equal(a, b) {
		t.Fatal("two seals of the same plaintext must differ (random nonce)")
	}
}

func TestOpenRejectsTamperingWrongKeyAndWrongAAD(t *testing.T) {
	box, _ := NewBox(newKey(t))
	ct, _ := box.Seal([]byte("secret"), []byte("user-1"))

	if _, err := box.Open(ct, []byte("user-2")); !errors.Is(err, ErrDecrypt) {
		t.Errorf("wrong additional data: got %v", err)
	}

	other, _ := NewBox(newKey(t))
	if _, err := other.Open(ct, []byte("user-1")); !errors.Is(err, ErrDecrypt) {
		t.Errorf("wrong key: got %v", err)
	}

	for i := range ct {
		bad := bytes.Clone(ct)
		bad[i] ^= 0x01
		if _, err := box.Open(bad, []byte("user-1")); !errors.Is(err, ErrDecrypt) {
			t.Fatalf("flipped byte %d accepted: %v", i, err)
		}
	}

	if _, err := box.Open(ct[:10], nil); !errors.Is(err, ErrDecrypt) {
		t.Errorf("truncated: got %v", err)
	}
	if _, err := box.Open(nil, nil); !errors.Is(err, ErrDecrypt) {
		t.Errorf("empty: got %v", err)
	}
}

func TestNewBoxKeySize(t *testing.T) {
	for _, n := range []int{0, 16, 31, 33} {
		if _, err := NewBox(make([]byte, n)); err == nil {
			t.Errorf("key size %d accepted", n)
		}
	}
}
