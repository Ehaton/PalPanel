// Package maint runs scheduled maintenance: restarts, backups (with NAS copies), and game updates.
package maint

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
)

// Secrets encrypts small values (the NAS password) with a key file only PalPanel's
// account can read, so the database alone doesn't reveal them.
type Secrets struct{ KeyFile string }

func (s Secrets) key() ([]byte, error) {
	k, err := os.ReadFile(s.KeyFile)
	if err == nil && len(k) == 32 {
		return k, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	k = make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	return k, os.WriteFile(s.KeyFile, k, 0o600)
}

// Seal encrypts plaintext with AES-256-GCM.
func (s Secrets) Seal(plain string) (string, error) {
	k, err := s.key()
	if err != nil {
		return "", err
	}
	block, _ := aes.NewCipher(k)
	gcm, _ := cipher.NewGCM(block)
	nonce := make([]byte, gcm.NonceSize())
	rand.Read(nonce)
	return base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(plain), nil)), nil
}

// Open decrypts a value from Seal.
func (s Secrets) Open(sealed string) (string, error) {
	k, err := s.key()
	if err != nil {
		return "", err
	}
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return "", err
	}
	block, _ := aes.NewCipher(k)
	gcm, _ := cipher.NewGCM(block)
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("sealed value is too short")
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return "", errors.New("can't decrypt the saved secret (was the key file replaced?)")
	}
	return string(plain), nil
}
