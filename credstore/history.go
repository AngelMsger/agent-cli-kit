package credstore

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// A session without a keychain cannot distinguish a fresh account from one
// saved by a desktop session. Keep an empty marker beside the fallback for
// each keychain account. A separate path avoids sharing a read-modify-write
// index and never uses a caller-supplied string as a path component.
func (s *Store) keychainMarker(account string) string {
	key := sha256.Sum256([]byte(s.service + "\x00" + account))
	return filepath.Join(s.dir, fmt.Sprintf(".keychain-%x", key))
}

// The OS probe is cached, but another process can change an account between
// operations. Reads (including dry runs) never create or remove markers.
func (s *Store) keychainFor(account string) (keychainState, error) {
	state, err := s.checkKeychain()
	if state != keychainUnavailable {
		return state, err
	}
	_, err = os.Lstat(s.keychainMarker(account))
	if os.IsNotExist(err) {
		return keychainUnavailable, nil
	}
	if err == nil {
		err = errors.New("account previously stored in a keychain unavailable in this session")
	}
	return keychainInaccessible, err
}

// Record intent before Set so an interrupted or ambiguous write cannot leave
// an untracked keychain credential. Clear only after confirmed absence.
func (s *Store) markKeychain(account string) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	path := s.keychainMarker(account)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if os.IsExist(err) {
		_, err = regularFileInfo(path)
		return err
	}
	if err != nil {
		return err
	}
	return f.Close()
}

func (s *Store) clearKeychainMarker(account string) error {
	path := s.keychainMarker(account)
	if _, err := regularFileInfo(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
