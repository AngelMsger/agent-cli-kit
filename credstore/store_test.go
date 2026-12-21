package credstore

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/zalando/go-keyring"
)

const testService = "example-cli"

// stubKeyring records whether it was touched, so a test can prove the store did
// NOT reach the OS keychain.
type stubKeyring struct {
	err       error
	setErr    error
	getErr    error
	deleteErr error
	touched   bool
	services  map[string]bool
	items     map[string]string
}

func newStub(err error) *stubKeyring {
	return &stubKeyring{err: err, services: map[string]bool{}, items: map[string]string{}}
}

func (s *stubKeyring) Get(service, account string) (string, error) {
	s.touched = true
	s.services[service] = true
	if s.getErr != nil {
		return "", s.getErr
	}
	if s.err != nil {
		return "", s.err
	}
	v, ok := s.items[account]
	if !ok {
		return "", keyring.ErrNotFound
	}
	return v, nil
}

func (s *stubKeyring) Set(service, account, secret string) error {
	if s.setErr != nil {
		return s.setErr
	}
	s.touched = true
	s.services[service] = true
	if s.err != nil {
		return s.err
	}
	s.items[account] = secret
	return nil
}

func (s *stubKeyring) Delete(service, account string) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	s.touched = true
	s.services[service] = true
	if s.err != nil {
		return s.err
	}
	delete(s.items, account)
	return nil
}

// newTestStore returns a store over stub whose availability probe answers
// available, as NewStore's would on a host with or without a default keychain.
func newTestStore(dir string, stub Backend, available bool) *Store {
	state := keychainUnavailable
	if available {
		state = keychainAvailable
	}
	return newTestStoreWithState(dir, stub, state, nil)
}

func newTestStoreWithState(dir string, stub Backend, state keychainState, probeErr error) *Store {
	s := NewStoreWithBackend(dir, testService, stub)
	s.probe = func() (keychainState, error) { return state, probeErr }
	return s
}

func TestSavePrefersTheKeychain(t *testing.T) {
	stub := newStub(nil)
	s := newTestStore(t.TempDir(), stub, true)

	backend, err := s.Save("host:basic", "hunter2")
	if err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	if backend != BackendKeychain {
		t.Fatalf("Save() backend = %q, want %q", backend, BackendKeychain)
	}
	got, err := s.Load("host:basic")
	if err != nil || got != "hunter2" {
		t.Fatalf("Load() = %q, %v; want the stored secret", got, err)
	}
}

func TestFallsBackToFileWhenTheKeychainAccountIsAbsent(t *testing.T) {
	dir := t.TempDir()
	stub := newStub(nil)
	stub.setErr = errors.New("keychain write denied")
	s := newTestStore(dir, stub, true)

	backend, err := s.Save("host:token", "tok")
	if err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	if backend != BackendFile {
		t.Fatalf("Save() backend = %q, want %q", backend, BackendFile)
	}
	got, err := s.Load("host:token")
	if err != nil || got != "tok" {
		t.Fatalf("Load() = %q, %v; want the file-stored secret", got, err)
	}
}

// The point of the whole exercise: with no default keychain, the store must not
// touch the OS keychain at all. On macOS that write is what raises the
// "Keychain Not Found / Reset To Defaults" system dialog and exits 154.
func TestNeverTouchesAnUnavailableKeychain(t *testing.T) {
	stub := newStub(nil)
	s := newTestStore(t.TempDir(), stub, false)

	backend, err := s.Save("host:session", "blob")
	if err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	if backend != BackendFile {
		t.Fatalf("Save() backend = %q, want %q", backend, BackendFile)
	}
	if _, err := s.Load("host:session"); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if err := s.Delete("host:session"); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if stub.touched {
		t.Fatal("the store reached the OS keychain despite no default keychain being available")
	}
}

func TestMissingSecretIsNotAnAccessError(t *testing.T) {
	s := newTestStore(t.TempDir(), newStub(nil), true)
	if _, err := s.Load("host:basic"); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("Load() error = %v, want ErrSecretNotFound", err)
	}
}

// A keychain that is present but inaccessible must NOT be reported as "no
// credential configured" — that would send the user off reconfiguring a
// credential that is already there.
func TestInaccessibleKeychainReportsAccessError(t *testing.T) {
	s := newTestStore(t.TempDir(), newStub(errors.New("sandboxed")), true)
	_, err := s.Load("host:basic")
	var access *StoreAccessError
	if !errors.As(err, &access) {
		t.Fatalf("Load() error = %v, want a StoreAccessError", err)
	}
	if access.Backend != BackendKeychain {
		t.Fatalf("access error backend = %q, want %q", access.Backend, BackendKeychain)
	}
}

// When the availability probe itself reports that a configured OS keychain or
// session bus is inaccessible (e.g. blocked by a sandbox), Store must neither
// reach the backend nor silently fall back on Save or hide failures on Load/Delete.
func TestInaccessibleProbeRefusesFallbackWithoutTouchingBackend(t *testing.T) {
	dir := t.TempDir()
	stub := newStub(nil)
	probeErr := errors.New("bus socket permission denied")
	s := newTestStoreWithState(dir, stub, keychainInaccessible, probeErr)

	backend, err := s.Save("host:pat", "tok")
	var access *StoreAccessError
	if backend != "" || !errors.As(err, &access) || !errors.Is(err, probeErr) {
		t.Fatalf("Save() = (%q, %v), want StoreAccessError wrapping probeErr", backend, err)
	}
	if _, statErr := os.Stat(s.credentialsPath()); !os.IsNotExist(statErr) {
		t.Fatalf("Save() created fallback file despite inaccessible probe: %v", statErr)
	}

	l := s.Lookup("host:pat")
	if l.Keychain != Failed || !errors.Is(l.KeychainErr, probeErr) || l.File != Miss {
		t.Fatalf("Lookup() = %+v, want Failed/Miss", l)
	}
	if _, err := s.Load("host:pat"); !errors.As(err, &access) || !errors.Is(err, probeErr) {
		t.Fatalf("Load() error = %v, want StoreAccessError wrapping probeErr", err)
	}

	// An existing file fallback still satisfies reads while the keychain is inaccessible.
	if err := s.fileSave("host:pat", "existing-file-secret"); err != nil {
		t.Fatal(err)
	}
	l = s.Lookup("host:pat")
	if l.Keychain != Failed || l.File != Hit || l.Secret != "existing-file-secret" || l.Err() != nil {
		t.Fatalf("Lookup() with existing fallback = %+v, want Failed/Hit", l)
	}

	// Delete still clears the file copy and reports the keychain access failure.
	delErr := s.Delete("host:pat")
	if !errors.As(delErr, &access) || !errors.Is(delErr, probeErr) {
		t.Fatalf("Delete() error = %v, want StoreAccessError wrapping probeErr", delErr)
	}
	if _, err := s.fileLoad("host:pat"); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("Delete() did not clear fallback file: %v", err)
	}
	if stub.touched {
		t.Fatal("Store touched backend despite inaccessible probe")
	}
}

func TestDeleteRemovesFromBothBackends(t *testing.T) {
	dir := t.TempDir()
	stub := newStub(nil)
	s := newTestStore(dir, stub, true)
	if _, err := s.Save("host:basic", "keychain-copy"); err != nil {
		t.Fatal(err)
	}
	if err := s.fileSave("host:basic", "file-copy"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("host:basic"); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, err := s.Load("host:basic"); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("Load() after Delete = %v, want ErrSecretNotFound", err)
	}
}

func TestFallbackFileIsNotWorldReadable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows fallback security uses per-user DPAPI, not POSIX mode bits")
	}
	dir := t.TempDir()
	s := newTestStore(dir, newStub(nil), false)
	if _, err := s.Save("host:basic", "hunter2"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "credentials"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("credentials file mode = %o, want 600", perm)
	}
}

// TestStoreUsesItsServiceName: each CLI keeps its secrets under its own keychain
// service, so two CLIs on one machine never read each other's entries.
func TestStoreUsesItsServiceName(t *testing.T) {
	stub := newStub(nil)
	s := newTestStore(t.TempDir(), stub, true)
	if _, err := s.Save("host:basic", "hunter2"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load("host:basic"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("host:basic"); err != nil {
		t.Fatal(err)
	}
	if len(stub.services) != 1 || !stub.services[testService] {
		t.Fatalf("keychain services used = %v, want only %q", stub.services, testService)
	}
}

// NewStore wires the platform probe and runs it at most once per store; a
// store over a caller-supplied backend never probes.
func TestProbeRunsOncePerSystemStoreOnly(t *testing.T) {
	calls := 0
	prev := probeKeychain
	probeKeychain = func() (keychainState, error) { calls++; return keychainUnavailable, nil }
	t.Cleanup(func() { probeKeychain = prev })

	s := NewStore(t.TempDir(), testService)
	for i := 0; i < 3; i++ {
		if _, err := s.Save("host:basic", "hunter2"); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("probe ran %d times for one store, want 1", calls)
	}

	stub := newStub(nil)
	if _, err := NewStoreWithBackend(t.TempDir(), testService, stub).Save("host:basic", "x"); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !stub.touched {
		t.Fatalf("a store over a supplied backend must skip the probe and use the backend (probe calls %d, touched %v)", calls, stub.touched)
	}
}

// MockInit and MockInitWithError bypass the OS probe so tests stay
// deterministic on headless Linux hosts and macOS sandboxes.
func TestMockInitBypassesPlatformProbe(t *testing.T) {
	prevProbe := probeKeychain
	prevMock := mockKeychain.Load()
	probeCalls := 0
	probeKeychain = func() (keychainState, error) {
		probeCalls++
		return keychainUnavailable, nil
	}
	t.Cleanup(func() {
		probeKeychain = prevProbe
		mockKeychain.Store(prevMock)
	})

	MockInit()
	dir := t.TempDir()
	s := NewStore(dir, testService)
	backend, err := s.Save("host:pat", "mock-secret")
	if err != nil || backend != BackendKeychain {
		t.Fatalf("Save() with MockInit = (%q, %v), want (%q, nil)", backend, err, BackendKeychain)
	}
	if got, err := s.Load("host:pat"); err != nil || got != "mock-secret" {
		t.Fatalf("Load() with MockInit = (%q, %v), want mock-secret", got, err)
	}

	injected := errors.New("mock locked")
	MockInitWithError(injected)
	s2 := NewStore(t.TempDir(), testService)
	var access *StoreAccessError
	if _, err := s2.Save("host:pat", "x"); !errors.As(err, &access) || !errors.Is(err, injected) {
		t.Fatalf("Save() with MockInitWithError = %v, want StoreAccessError wrapping injected", err)
	}
	if probeCalls != 0 {
		t.Fatalf("platform probe ran %d times despite MockInit", probeCalls)
	}
}

func TestFallbackReplacesWideFilePrivately(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses DPAPI")
	}
	s := newTestStore(t.TempDir(), newStub(nil), false)
	if err := s.fileSave("other", "keep"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(s.credentialsPath(), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(s.credentialsPath())
	if err != nil {
		t.Fatal(err)
	}
	if backend, err := s.Save("account", "token"); backend != BackendFile || err != nil {
		t.Fatalf("save = %q, %v", backend, err)
	}
	after, err := os.Stat(s.credentialsPath())
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) || after.Mode().Perm() != 0o600 {
		t.Fatalf("expected private replacement, got %v", after.Mode())
	}
	if got, err := s.Load("other"); err != nil || got != "keep" {
		t.Fatal("lost other account")
	}
}

func TestFallbackRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	s := newTestStore(dir, newStub(nil), false)
	target := filepath.Join(dir, "other")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, s.credentialsPath()); err != nil {
		t.Skip(err)
	}
	if _, err := s.Save("account", "token"); err == nil {
		t.Fatal("saved via a symlink")
	}
	var access *StoreAccessError
	if _, err := s.Load("account"); !errors.As(err, &access) {
		t.Fatalf("load = %v", err)
	}
	if err := s.Delete("account"); err == nil {
		t.Fatal("deleted via a symlink")
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "{}" {
		t.Fatal("symlink target changed")
	}
}

func TestFallbackRejectsNullMapWithoutOverwritingIt(t *testing.T) {
	s := newTestStore(t.TempDir(), newStub(nil), false)
	data, err := encodeCredentialFile([]byte("null"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.credentialsPath(), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save("account", "secret"); err == nil {
		t.Fatal("accepted a null credential map")
	}
	if got, err := os.ReadFile(s.credentialsPath()); err != nil || string(got) != string(data) {
		t.Fatal("invalid credential file was overwritten")
	}
}
