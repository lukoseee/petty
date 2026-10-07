// Package crypto encrypts small secrets (OAuth refresh tokens) at rest with
// AES-256-GCM.
//
// Ciphertext layout: version(1) || nonce(12) || sealed(plaintext || tag(16)).
// The version byte allows key rotation or algorithm changes later.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
)

// KeySize is the required key length (AES-256).
const KeySize = 32

const version1 byte = 1

var ErrDecrypt = errors.New("crypto: decryption failed")

// Box seals and opens values with a single AES-256-GCM key.
type Box struct {
	aead cipher.AEAD
}

// NewBox returns a Box for a 32-byte key.
func NewBox(key []byte) (*Box, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("crypto: key must be %d bytes, got %d", KeySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Seal encrypts plaintext. additionalData (may be nil) is authenticated but
// not encrypted; the same value must be passed to Open. Binding ciphertext to
// e.g. the owning user id prevents swapping encrypted values between rows.
func (b *Box) Seal(plaintext, additionalData []byte) ([]byte, error) {
	nonceSize := b.aead.NonceSize()
	out := make([]byte, 1+nonceSize, 1+nonceSize+len(plaintext)+b.aead.Overhead())
	out[0] = version1
	if _, err := rand.Read(out[1 : 1+nonceSize]); err != nil {
		return nil, err
	}
	return b.aead.Seal(out, out[1:1+nonceSize], plaintext, additionalData), nil
}

// Open decrypts a value produced by Seal.
func (b *Box) Open(ciphertext, additionalData []byte) ([]byte, error) {
	nonceSize := b.aead.NonceSize()
	if len(ciphertext) < 1+nonceSize+b.aead.Overhead() || ciphertext[0] != version1 {
		return nil, ErrDecrypt
	}
	pt, err := b.aead.Open(nil, ciphertext[1:1+nonceSize], ciphertext[1+nonceSize:], additionalData)
	if err != nil {
		return nil, ErrDecrypt
	}
	return pt, nil
}
