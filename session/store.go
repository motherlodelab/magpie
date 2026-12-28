package session

import (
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
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/zalando/go-keyring"
)

// errSessionNotFound is the internal miss sentinel shared by keyringStore and
// fileStore; Store methods map it to ErrNoSession at the package boundary.
var errSessionNotFound = errors.New("session not found")

// --- crypto (matches Desktop sessions_store.go byte-for-byte) ---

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
	if err == nil {
		h := sha256.New()
		h.Write(id)
		h.Write([]byte("magpie-sessions-v1"))
		return h.Sum(nil), nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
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

// --- keyring store ---

type keyringClient struct {
	set func(service, user, password string) error
	get func(service, user string) (string, error)
	del func(service, user string) error
}

func realKeyringClient() keyringClient {
	return keyringClient{set: keyring.Set, get: keyring.Get, del: keyring.Delete}
}

const (
	sessionKeyringService = "magpie"
	sessionKeyringIndex   = "__sessions__"
	// Windows refuses passwords over 2,560 bytes and macOS caps base64 near 3,000.
	maxKeyringBlob = 2560
)

type keyringStore struct{ c keyringClient }

func newKeyringStore(c keyringClient) *keyringStore { return &keyringStore{c: c} }

func (k *keyringStore) domains() ([]string, error) {
	raw, err := k.c.get(sessionKeyringService, sessionKeyringIndex)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("session: keyring index: %w", err)
	}
	var ds []string
	if err := json.Unmarshal([]byte(raw), &ds); err != nil {
		return nil, fmt.Errorf("session: keyring index parse: %w", err)
	}
	return ds, nil
}

func (k *keyringStore) setIndex(domains []string) error {
	raw, err := json.Marshal(domains)
	if err != nil {
		return fmt.Errorf("session: keyring index encode: %w", err)
	}
	if err := k.c.set(sessionKeyringService, sessionKeyringIndex, string(raw)); err != nil {
		return fmt.Errorf("session: keyring index write: %w", err)
	}
	return nil
}

func (k *keyringStore) Save(s Session) error {
	blob, err := seal(s)
	if err != nil {
		return err
	}
	if len(blob) > maxKeyringBlob {
		return fmt.Errorf("session: keyring save %s: %w", s.Domain, keyring.ErrSetDataTooBig)
	}
	if err := k.c.set(sessionKeyringService, s.Domain, blob); err != nil {
		return fmt.Errorf("session: keyring save %s: %w", s.Domain, err)
	}
	domains, err := k.domains()
	if err != nil {
		return err
	}
	if !slices.Contains(domains, s.Domain) {
		if err := k.setIndex(append(domains, s.Domain)); err != nil {
			return err
		}
	}
	return nil
}

func (k *keyringStore) Get(domain string) (Session, error) {
	blob, err := k.c.get(sessionKeyringService, domain)
	if errors.Is(err, keyring.ErrNotFound) {
		return Session{}, fmt.Errorf("%w: %s", errSessionNotFound, domain)
	}
	if err != nil {
		return Session{}, fmt.Errorf("session: keyring get %s: %w", domain, err)
	}
	return openBlob(blob)
}

func (k *keyringStore) List() ([]Session, error) {
	domains, err := k.domains()
	if err != nil {
		return nil, err
	}
	var out []Session
	for _, d := range domains {
		s, err := k.Get(d)
		if err != nil {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

func (k *keyringStore) Delete(domain string) error {
	domains, err := k.domains()
	if err != nil {
		return err
	}
	delErr := k.c.del(sessionKeyringService, domain)
	known := slices.Contains(domains, domain)
	if !known && (delErr == nil || errors.Is(delErr, keyring.ErrNotFound)) {
		return fmt.Errorf("%w: %s", errSessionNotFound, domain)
	}
	if delErr != nil && !errors.Is(delErr, keyring.ErrNotFound) {
		return fmt.Errorf("session: keyring delete %s: %w", domain, delErr)
	}
	if known {
		if err := k.setIndex(slices.DeleteFunc(domains, func(d string) bool { return d == domain })); err != nil {
			return err
		}
	}
	return nil
}

// --- file store (AES-GCM sealed blobs in 0600 sessions.json) ---

type sessionsFile struct {
	Version  int               `json:"version"`
	Sessions map[string]string `json:"sessions"`
}

type fileStore struct {
	path string
	mu   sync.Mutex
}

func newFileStore(dir string) *fileStore {
	return &fileStore{path: filepath.Join(dir, "sessions.json")}
}

func (f *fileStore) read() (sessionsFile, error) {
	raw, err := os.ReadFile(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return sessionsFile{Version: 1, Sessions: map[string]string{}}, nil
	}
	if err != nil {
		return sessionsFile{}, fmt.Errorf("session: read %s: %w", f.path, err)
	}
	var env sessionsFile
	if err := json.Unmarshal(raw, &env); err != nil {
		return sessionsFile{}, fmt.Errorf("session: parse %s: %w", f.path, err)
	}
	return env, nil
}

func (f *fileStore) write(env sessionsFile) error {
	env.Version = 1
	raw, err := json.Marshal(env)
	if err != nil {
		return fmt.Errorf("session: encode sessions file: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return fmt.Errorf("session: mkdir %s: %w", filepath.Dir(f.path), err)
	}
	if err := writeFileAtomic(f.path, raw, 0o600); err != nil {
		return fmt.Errorf("session: write %s: %w", f.path, err)
	}
	return nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	if realPath, err := filepath.EvalSymlinks(path); err == nil {
		path = realPath
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }() //nolint:errcheck // no-op after successful rename
	_, err = f.Write(data)
	if err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (f *fileStore) Save(s Session) error {
	blob, err := seal(s)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	env, err := f.read()
	if err != nil {
		return err
	}
	if env.Sessions == nil {
		env.Sessions = map[string]string{}
	}
	env.Sessions[s.Domain] = blob
	return f.write(env)
}

func (f *fileStore) Get(domain string) (Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	env, err := f.read()
	if err != nil {
		return Session{}, err
	}
	blob, ok := env.Sessions[domain]
	if !ok {
		return Session{}, fmt.Errorf("%w: %s", errSessionNotFound, domain)
	}
	return openBlob(blob)
}

func (f *fileStore) List() ([]Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	env, err := f.read()
	if err != nil {
		return nil, err
	}
	domains := make([]string, 0, len(env.Sessions))
	for d := range env.Sessions {
		domains = append(domains, d)
	}
	sort.Strings(domains)
	var out []Session
	for _, d := range domains {
		s, err := openBlob(env.Sessions[d])
		if err != nil {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

func (f *fileStore) Delete(domain string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	env, err := f.read()
	if err != nil {
		return err
	}
	if _, ok := env.Sessions[domain]; !ok {
		return fmt.Errorf("%w: %s", errSessionNotFound, domain)
	}
	delete(env.Sessions, domain)
	return f.write(env)
}

// --- storePair (keyring primary + 0600 file fallback) ---

type storePair struct {
	keyring *keyringStore
	file    *fileStore

	mu        sync.Mutex
	fileOnly  bool
	oversized map[string]bool
}

func (p *storePair) Save(s Session) error {
	if !p.isFileOnly() {
		err := p.keyring.Save(s)
		tooBig := errors.Is(err, keyring.ErrSetDataTooBig)
		if p.markOversized(s.Domain, tooBig) && tooBig {
			return p.file.Save(s)
		}
		if err == nil {
			return nil
		}
		_ = p.keyring.Delete(s.Domain) //nolint:errcheck // best effort: drop stale smaller keyring copy when falling back to file
		if !tooBig {
			p.memoizeFile()
		}
	}
	return p.file.Save(s)
}

func (p *storePair) Get(domain string) (Session, error) {
	if !p.isFileOnly() {
		s, err := p.keyring.Get(domain)
		if err == nil {
			return s, nil
		}
		if errors.Is(err, errSessionNotFound) {
			return p.file.Get(domain)
		}
		p.memoizeFile()
	}
	return p.file.Get(domain)
}

func (p *storePair) List() ([]Session, error) {
	var merged []Session
	if !p.isFileOnly() {
		if ss, err := p.keyring.List(); err == nil {
			merged = append(merged, ss...)
		} else {
			p.memoizeFile()
		}
	}
	ss, err := p.file.List()
	if err != nil {
		return nil, err
	}
	merged = append(merged, ss...)
	best := make(map[string]Session, len(merged))
	for _, s := range merged {
		if b, ok := best[s.Domain]; !ok || s.CapturedAt.After(b.CapturedAt) {
			best[s.Domain] = s
		}
	}
	out := make([]Session, 0, len(best))
	for _, s := range best {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	return out, nil
}

func (p *storePair) Delete(domain string) error {
	krErr := errSessionNotFound
	if !p.isFileOnly() {
		if krErr = p.keyring.Delete(domain); krErr != nil && !errors.Is(krErr, errSessionNotFound) {
			p.memoizeFile()
		}
	}
	fiErr := p.file.Delete(domain)
	switch {
	case krErr == nil || fiErr == nil:
		return nil
	case errors.Is(krErr, errSessionNotFound) && errors.Is(fiErr, errSessionNotFound):
		return fmt.Errorf("%w: %s", errSessionNotFound, domain)
	case !errors.Is(fiErr, errSessionNotFound):
		return fiErr
	default:
		return krErr
	}
}

func (p *storePair) isFileOnly() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fileOnly
}

func (p *storePair) markOversized(domain string, over bool) (was bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	was = p.oversized[domain]
	if over && p.oversized == nil {
		p.oversized = map[string]bool{}
	}
	if over {
		p.oversized[domain] = true
	} else {
		delete(p.oversized, domain)
	}
	return was
}

func (p *storePair) memoizeFile() {
	p.mu.Lock()
	p.fileOnly = true
	p.mu.Unlock()
}

// --- exported Store ---

// Store manages sealed login sessions in the OS keyring (primary) and a
// 0600 AES-GCM file (<dir>/sessions.json, fallback).
type Store struct {
	pair *storePair
	mu   sync.Mutex
	now  func() time.Time
}

// Open returns a Store backed by the OS keyring and <dir>/sessions.json.
func Open(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("session: store directory is required")
	}
	return &Store{
		pair: &storePair{
			keyring: newKeyringStore(realKeyringClient()),
			file:    newFileStore(dir),
		},
		now: time.Now,
	}, nil
}

// Save seals and persists s under its normalized domain.
func (s *Store) Save(sess Session) error {
	sess.Domain = NormalizeDomain(sess.Domain)
	if sess.Domain == "" {
		return errors.New("session: domain is required")
	}
	if sess.CapturedAt.IsZero() {
		sess.CapturedAt = s.now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pair.Save(sess)
}

// Get loads and unseals the session stored for domain. Missing entries return
// an error wrapping ErrNoSession.
func (s *Store) Get(domain string) (Session, error) {
	d := NormalizeDomain(domain)
	if d == "" {
		return Session{}, fmt.Errorf("%w: empty domain", ErrNoSession)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getLocked(d)
}

func (s *Store) getLocked(domain string) (Session, error) {
	sess, err := s.pair.Get(domain)
	if err != nil {
		if errors.Is(err, errSessionNotFound) {
			return Session{}, fmt.Errorf("%w: %s", ErrNoSession, domain)
		}
		return Session{}, err
	}
	return sess, nil
}

// Delete removes the stored session for domain from both stores. Missing
// entries return an error wrapping ErrNoSession.
func (s *Store) Delete(domain string) error {
	d := NormalizeDomain(domain)
	if d == "" {
		return errors.New("session: domain is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.pair.Delete(d)
	if errors.Is(err, errSessionNotFound) {
		return fmt.Errorf("%w: %s", ErrNoSession, d)
	}
	return err
}

// List returns metadata-only summaries sorted by domain. Cookie values are
// never returned (§5.7.1).
func (s *Store) List() ([]Meta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sessions, err := s.pair.List()
	if err != nil {
		return nil, err
	}
	out := make([]Meta, 0, len(sessions))
	for _, sess := range sessions {
		out = append(out, Meta{
			Domain:      sess.Domain,
			CapturedAt:  sess.CapturedAt,
			LastUsedAt:  sess.LastUsedAt,
			Expired:     !sess.ExpiredAt.IsZero(),
			ExpiredAt:   sess.ExpiredAt,
			CookieCount: len(sess.Cookies),
		})
	}
	return out, nil
}

// MarkExpired stamps ExpiredAt on the session stored for domain. Missing
// entries return an error wrapping ErrNoSession.
func (s *Store) MarkExpired(domain string) error {
	return s.SetExpired(domain, true)
}

// SetExpired marks or clears the expired flag on the session stored for domain.
func (s *Store) SetExpired(domain string, expired bool) error {
	d := NormalizeDomain(domain)
	if d == "" {
		return fmt.Errorf("%w: empty domain", ErrNoSession)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, err := s.getLocked(d)
	if err != nil {
		return err
	}
	var at time.Time
	if expired {
		at = s.now().UTC()
	}
	if sess.ExpiredAt.IsZero() == at.IsZero() {
		return nil
	}
	sess.ExpiredAt = at
	return s.pair.Save(sess)
}
