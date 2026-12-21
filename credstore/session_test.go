package credstore

import (
	"errors"
	"os"
	"testing"

	"github.com/zalando/go-keyring"
)

func TestKeychainCredentialAcrossSessions(t *testing.T) {
	dir := t.TempDir()
	desktop := newStub(nil)
	offline := newStub(nil)
	const account = "example.com:pat"
	if backend, err := newTestStore(dir, desktop, true).Save(account, "first"); err != nil || backend != BackendKeychain {
		t.Fatalf("desktop save = %q, %v", backend, err)
	}
	headless := func() *Store { return newTestStore(dir, offline, false) }
	var access *StoreAccessError
	if backend, err := headless().Save(account, "second"); backend != "" || !errors.As(err, &access) {
		t.Fatalf("headless save = %q, %v", backend, err)
	}
	if _, err := os.Stat(headless().credentialsPath()); !os.IsNotExist(err) {
		t.Fatalf("headless save touched the fallback: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := headless().Delete(account); !errors.As(err, &access) {
			t.Fatalf("headless delete = %v", err)
		}
		if l := headless().Lookup(account); l.Keychain != Failed || !errors.As(l.Err(), &access) {
			t.Fatalf("hidden keychain reported as absent: %+v", l)
		}
	}
	if got, err := newTestStore(dir, desktop, true).Load(account); err != nil || got != "first" {
		t.Fatal("the desktop credential changed")
	}

	other := headless()
	other.service = "another-service"
	if err := other.Delete(account); err != nil {
		t.Fatalf("unrelated service blocked: %v", err)
	}
	if backend, err := headless().Save("another-account", "token"); backend != BackendFile || err != nil {
		t.Fatalf("unrelated account blocked: %q, %v", backend, err)
	}
	if err := newTestStore(dir, desktop, true).Delete(account); err != nil {
		t.Fatal(err)
	}
	if backend, err := headless().Save(account, "second"); backend != BackendFile || err != nil {
		t.Fatalf("headless save after desktop logout = %q, %v", backend, err)
	}
	if got, err := headless().Load(account); err != nil || got != "second" {
		t.Fatal("fresh store did not read fallback")
	}
	for i := 0; i < 2; i++ {
		if err := headless().Delete(account); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := headless().Load("another-account"); err != nil || got != "token" {
		t.Fatal("unrelated credential lost")
	}
	if offline.touched {
		t.Fatal("headless session contacted the keychain")
	}
}

func TestKeychainHistoryClearedOnlyAfterConfirmation(t *testing.T) {
	dir := t.TempDir()
	stub := newStub(nil)
	s := newTestStore(dir, stub, true)
	if _, err := s.Save("account", "old"); err != nil {
		t.Fatal(err)
	}
	stub.deleteErr = errors.New("locked")
	if err := s.Delete("account"); err == nil {
		t.Fatal("failed delete reported success")
	}
	if err := newTestStore(dir, stub, false).Delete("account"); err == nil {
		t.Fatal("failed delete lost keychain history")
	}
	stub.setErr, stub.getErr = errors.New("denied"), keyring.ErrNotFound
	delete(stub.items, "account")
	if backend, err := s.Save("account", "new"); err != nil || backend != BackendFile {
		t.Fatalf("save after confirmed absence = %q, %v", backend, err)
	}
	if err := newTestStore(dir, stub, false).Delete("account"); err != nil {
		t.Fatalf("stale keychain history: %v", err)
	}
}

func TestKeychainMarkerFollowsAccountChangesBetweenProbes(t *testing.T) {
	dir := t.TempDir()
	desktop := newTestStore(dir, newStub(nil), true)
	headless := newTestStore(dir, newStub(nil), false)
	const account = "host:pat"
	if _, err := headless.Save(account, "file"); err != nil {
		t.Fatal(err)
	}
	if _, err := desktop.Save(account, "desktop"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(desktop.keychainMarker(account))
	if err != nil || info.Size() != 0 {
		t.Fatal("expected an empty keychain marker")
	}
	var access *StoreAccessError
	if _, err := headless.Load(account); !errors.As(err, &access) {
		t.Fatalf("session missed a new keychain marker: %v", err)
	}
	if err := desktop.Delete(account); err != nil {
		t.Fatal(err)
	}
	if _, err := headless.Load(account); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("session retained a stale marker: %v", err)
	}
}

func TestMarkerFailurePreventsUntrackedKeychainSave(t *testing.T) {
	stub := newStub(nil)
	s := newTestStore(t.TempDir(), stub, true)
	if err := os.Mkdir(s.keychainMarker("account"), 0o700); err != nil {
		t.Fatal(err)
	}
	var access *StoreAccessError
	backend, err := s.Save("account", "secret")
	if backend != "" || !errors.As(err, &access) || access.Backend != BackendFile || stub.touched {
		t.Fatalf("marker failure: backend=%q err=%v touched=%t", backend, err, stub.touched)
	}
	if _, err := os.Stat(s.credentialsPath()); !os.IsNotExist(err) {
		t.Fatalf("unexpected file fallback: %v", err)
	}
}
