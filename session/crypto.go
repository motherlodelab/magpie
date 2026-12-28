package session

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"

	"github.com/zalando/go-keyring"
)

// --- sealed blob crypto (AES-256-GCM; format shared with the desktop shell) ---

var (
	machineIDPath = "/etc/machine-id"
	sealKeyring   = realKeyringClient()
	sealKeyMemo   struct {
		mu  sync.Mutex
		key []byte
	}
)

const sealKeyUser = "__seal_key__"

func sessionKey() ([]byte, error) {
	sealKeyMemo.mu.Lock()
	defer sealKeyMemo.mu.Unlock()
	if sealKeyMemo.key != nil {
		return sealKeyMemo.key, nil
	}
	key, err := loadSealKey()
	if err != nil {
		return nil, err
	}
	sealKeyMemo.key = key
	return key, nil
}

func loadSealKey() ([]byte, error) {
	id, err := os.ReadFile(machineIDPath)
	if err == nil && len(bytes.TrimSpace(id)) > 0 {
		h := sha256.New()
		h.Write(id)
		h.Write([]byte("magpie-sessions-v1"))
		return h.Sum(nil), nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("session: read %s: %w", machineIDPath, err)
	}
	stored, err := sealKeyring.get(sessionKeyringService, sealKeyUser)
	if errors.Is(err, keyring.ErrNotFound) {
		fresh := make([]byte, 32)
		if _, err := rand.Read(fresh); err != nil {
			return nil, fmt.Errorf("session: new seal key: %w", err)
		}
		if err := sealKeyring.set(sessionKeyringService, sealKeyUser, base64.StdEncoding.EncodeToString(fresh)); err != nil {
			return nil, keyringDown(err)
		}
		stored, err = sealKeyring.get(sessionKeyringService, sealKeyUser)
	}
	if err != nil {
		return nil, keyringDown(err)
	}
	key, err := base64.StdEncoding.DecodeString(stored)
	if err != nil || len(key) != 32 {
		return nil, errors.New("session: stored seal key is damaged")
	}
	return key, nil
}

func keyringDown(err error) error {
	return fmt.Errorf("session: OS keyring unavailable for seal key: %w", err)
}

func newGCM() (cipher.AEAD, error) {
	key, err := sessionKey()
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("session: cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("session: gcm: %w", err)
	}
	return gcm, nil
}

func seal(s Session) (string, error) {
	plain, err := json.Marshal(s)
	if err != nil {
		return "", fmt.Errorf("session: encode session %s: %w", s.Domain, err)
	}
	return sealBytes(plain)
}

func openBlob(blob string) (Session, error) {
	plain, err := openBytes(blob)
	if err != nil {
		return Session{}, err
	}
	var s Session
	if err := json.Unmarshal(plain, &s); err != nil {
		return Session{}, fmt.Errorf("session: parse sealed blob: %w", err)
	}
	return s, nil
}

func sealBytes(plain []byte) (string, error) {
	gcm, err := newGCM()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("session: nonce: %w", err)
	}
	return base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, plain, nil)), nil
}

func openBytes(blob string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(blob)
	if err != nil {
		return nil, fmt.Errorf("session: blob encoding: %w", err)
	}
	gcm, err := newGCM()
	if err != nil {
		return nil, err
	}
	if len(raw) < gcm.NonceSize() {
		return nil, fmt.Errorf("session: blob truncated (%d bytes)", len(raw))
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return nil, fmt.Errorf("session: decrypt (corrupt or foreign blob): %w", err)
	}
	return plain, nil
}
