// Package credstore persists secrets for a CLI. It prefers the OS keychain and
// falls back to a protected file when no keychain is available or the account
// is confirmed absent there. Inaccessible existing credentials are not replaced.
//
// Every program that reads a CLI's credentials (the CLI itself, or a desktop
// app built on it) must agree byte for byte on where a credential is kept: the
// same keychain service name and the same fallback file. Sharing this one Store
// is how they stay in step, so a credential saved by either is found by the
// other, including on hosts without a usable keychain.
package credstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/zalando/go-keyring"
)

// CredentialsFileName is the fallback file, inside the Store's directory, that
// holds secrets when no keychain is available.
const CredentialsFileName = "credentials"

// ErrSecretNotFound is returned by a Store when no secret exists for an account.
var ErrSecretNotFound = errors.New("secret not found")

// keychainState classifies whether the host OS keychain should be attempted.
type keychainState int

const (
	// keychainAvailable means the host exposes an OS keychain that Store
	// should attempt directly.
	keychainAvailable keychainState = iota
	// keychainUnavailable means this host/session has no OS keychain (for
	// example, no macOS default keychain, or a Linux session without a
	// Freedesktop Secret Service or login/default collection), so Store routes
	// straight to the protected file fallback.
	keychainUnavailable
	// keychainInaccessible means the host appears to configure an OS keychain
	// or D-Bus session, but probing it failed (for example, sandbox-denied
	// socket access). Store refuses ambiguous fallback and reports a
	// StoreAccessError instead.
	keychainInaccessible
)

var mockKeychain atomic.Bool

// MockInit replaces the system keyring with an in-memory mock for tests and
// bypasses the OS keychain availability probe for stores created by NewStore.
// Unlike calling keyring.MockInit directly, this keeps tests deterministic on
// headless Linux hosts and macOS sandboxes where no OS keychain is present.
func MockInit() {
	mockKeychain.Store(true)
	keyring.MockInit()
}

// MockInitWithError replaces the system keyring with a mock that fails every
// operation with err and bypasses the OS keychain availability probe for stores
// created by NewStore.
func MockInitWithError(err error) {
	mockKeychain.Store(true)
	keyring.MockInitWithError(err)
}

// StoreAccessError means a credential-store operation could not complete
// safely. It is distinct from ErrSecretNotFound: an inaccessible store is not
// evidence that a credential is absent or has been successfully replaced.
type StoreAccessError struct {
	Backend string
	Err     error
}

func (e *StoreAccessError) Error() string {
	return fmt.Sprintf("%s credential store operation could not complete safely; a stored credential may remain usable; retry with access to the host user environment and unlocked OS keychain or restore credential-file access", e.Backend)
}

func (e *StoreAccessError) Unwrap() error { return e.Err }

// PartialSaveError means the new credential reached Backend, but an older
// fallback could not be removed. Callers must report partial persistence rather
// than claim either a complete login or that nothing was stored.
type PartialSaveError struct {
	Backend string
	Err     error
}

func (e *PartialSaveError) Error() string {
	return "credential stored in " + e.Backend + ", but the older file credential could not be removed; restore configuration-directory access and retry saving before relying on this login"
}

func (e *PartialSaveError) Unwrap() error { return e.Err }

// Backend is the OS keychain a Store writes to. Exported so callers can supply
// a stub in tests; NewStore wires the real one.
type Backend interface {
	Get(service, account string) (string, error)
	Set(service, account, secret string) error
	Delete(service, account string) error
}

type systemKeyring struct{}

func (systemKeyring) Get(service, account string) (string, error) {
	return keyring.Get(service, account)
}
func (systemKeyring) Set(service, account, secret string) error {
	return keyring.Set(service, account, secret)
}
func (systemKeyring) Delete(service, account string) error {
	return keyring.Delete(service, account)
}

// Store persists secrets, preferring the OS keychain over its file fallback.
// Windows encrypts the fallback with per-user DPAPI; other platforms write a
// 0600 file.
type Store struct {
	dir     string // config directory for the file fallback
	service string // keychain service name, usually the CLI's binary name
	keyring Backend

	// probe reports whether the OS keychain is available, absent, or
	// inaccessible; see checkKeychain. Its answer is cached per store because
	// it depends on host session state (HOME, D-Bus). nil means always attempt
	// the backend.
	probe      func() (keychainState, error)
	probeOnce  sync.Once
	probeState keychainState
	probeErr   error
}

// Backend names reported by Save.
const (
	BackendKeychain = "keychain"
	BackendFile     = "file"
)

// NewStore returns a Store that keeps secrets under the keychain service name
// service, with its file fallback in dir.
func NewStore(dir, service string) *Store {
	s := NewStoreWithBackend(dir, service, systemKeyring{})
	s.probe = func() (keychainState, error) {
		if mockKeychain.Load() {
			return keychainAvailable, nil
		}
		return probeKeychain()
	}
	return s
}

// NewStoreWithBackend returns a Store using the supplied keychain backend. It
// skips the OS availability probe and always attempts b, because the probe
// guards the system keychain only; tests rely on this to behave the same on
// every OS.
func NewStoreWithBackend(dir, service string, b Backend) *Store {
	return &Store{dir: dir, service: service, keyring: b}
}

// checkKeychain reports whether the OS keychain is available, absent, or
// inaccessible. On macOS a missing default keychain must be detected BEFORE the
// write to avoid a destructive system dialog (available_darwin.go). On Linux
// and Unix it detects sessions without a Freedesktop Secret Service or
// login/default collection without spawning dbus-launch (available_unix.go).
func (s *Store) checkKeychain() (keychainState, error) {
	if s.probe == nil {
		return keychainAvailable, nil
	}
	s.probeOnce.Do(func() { s.probeState, s.probeErr = s.probe() })
	return s.probeState, s.probeErr
}

// Save stores secret for account and returns the backend that accepted it.
// A failed keychain write only falls back when Get confirms the account is
// absent. A successful keychain write removes this account's old file copy;
// a cleanup failure returns the backend with a PartialSaveError. In general, a
// non-empty backend together with an error means persistence reached that
// backend but did not complete; callers must check both return values.
func (s *Store) Save(account, secret string) (string, error) {
	state, probeErr := s.keychainFor(account)
	switch state {
	case keychainInaccessible:
		return "", &StoreAccessError{Backend: BackendKeychain, Err: probeErr}
	case keychainAvailable:
		if err := s.markKeychain(account); err != nil {
			return "", &StoreAccessError{Backend: BackendFile, Err: err}
		}
		setErr := s.keyring.Set(s.service, account, secret)
		if setErr == nil {
			// A later keychain outage must not expose an older file credential.
			if err := s.fileDelete(account); err != nil {
				return BackendKeychain, &PartialSaveError{Backend: BackendKeychain, Err: err}
			}
			return BackendKeychain, nil
		}
		// A failed write may leave an older value behind, even if the keychain
		// is temporarily unreadable. Do not report a file save as successful
		// when a fresh Load could prefer that older value after recovery.
		if _, err := s.keyring.Get(s.service, account); !secretMissing(err) {
			return "", &StoreAccessError{Backend: BackendKeychain, Err: errors.Join(setErr, err)}
		}
		if err := s.clearKeychainMarker(account); err != nil {
			return "", &StoreAccessError{Backend: BackendFile, Err: err}
		}
	}
	if err := s.fileSave(account, secret); err != nil {
		return "", err
	}
	return BackendFile, nil
}

// Load retrieves the secret for account, trying the keychain then the file.
// It returns ErrSecretNotFound when neither holds a value.
func (s *Store) Load(account string) (string, error) {
	l := s.Lookup(account)
	return l.Secret, l.Err()
}

// Delete removes the secret for account from both backends. Missing entries
// are not an error.
func (s *Store) Delete(account string) error {
	var keychainErr error
	state, probeErr := s.keychainFor(account)
	switch state {
	case keychainInaccessible:
		keychainErr = &StoreAccessError{Backend: BackendKeychain, Err: probeErr}
	case keychainAvailable:
		if err := s.keyring.Delete(s.service, account); err != nil && !secretMissing(err) {
			// Backend errors may include request data. Report the operation and
			// recovery without echoing credential material supplied by a backend.
			keychainErr = &StoreAccessError{Backend: BackendKeychain, Err: err}
		} else if err := s.clearKeychainMarker(account); err != nil {
			keychainErr = &StoreAccessError{Backend: BackendFile, Err: err}
		}
	}
	return errors.Join(keychainErr, s.fileDelete(account))
}

func secretMissing(err error) bool {
	return errors.Is(err, keyring.ErrNotFound) || errors.Is(err, ErrSecretNotFound)
}

func (s *Store) credentialsPath() string {
	return filepath.Join(s.dir, CredentialsFileName)
}

func regularFileInfo(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err == nil && !info.Mode().IsRegular() {
		return nil, &os.PathError{Op: "lstat", Path: path, Err: errors.New("expected a regular file")}
	}
	return info, err
}

func (s *Store) fileReadAll() (map[string]string, error) {
	path := s.credentialsPath()
	before, err := regularFileInfo(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(before, info) {
		return nil, errors.New("credential file changed while opening")
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	if len(raw) > 0 {
		decoded, err := decodeCredentialFile(raw)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(decoded, &m); err != nil {
			return nil, err
		}
		if m == nil {
			return nil, errors.New("expected a credential map")
		}
	}
	return m, nil
}

func (s *Store) fileWriteAll(m map[string]string) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	encoded, err := encodeCredentialFile(out)
	if err != nil {
		return err
	}
	// Writing in place would preserve overly broad permissions and expose
	// partial writes. Publish a private file only after closing it successfully.
	tmp, err := os.CreateTemp(s.dir, ".credentials-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.credentialsPath())
}

func (s *Store) fileSave(account, secret string) error {
	m, err := s.fileReadAll()
	if err != nil {
		return err
	}
	m[account] = secret
	return s.fileWriteAll(m)
}

func (s *Store) fileLoad(account string) (string, error) {
	m, err := s.fileReadAll()
	if err != nil {
		return "", err
	}
	secret, ok := m[account]
	if !ok {
		return "", ErrSecretNotFound
	}
	return secret, nil
}

func (s *Store) fileDelete(account string) error {
	m, err := s.fileReadAll()
	if err != nil {
		return err
	}
	if _, ok := m[account]; !ok {
		return nil
	}
	delete(m, account)
	return s.fileWriteAll(m)
}
