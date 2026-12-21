//go:build (dragonfly && cgo) || (freebsd && cgo) || linux || netbsd || openbsd

package credstore

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	dbus "github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

func withRuntimeDir(t *testing.T, dir string) {
	t.Helper()
	prev := runtimeDir
	runtimeDir = func() string { return dir }
	t.Cleanup(func() { runtimeDir = prev })
}

// startSessionBus launches an isolated dbus-daemon --session with a minimal
// configuration (no .service activation directories) so tests never depend on
// or mutate the host's D-Bus session.
func startSessionBus(t *testing.T, socketPath string) string {
	t.Helper()
	daemon, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon not installed")
	}
	cfgPath := filepath.Join(t.TempDir(), "session.conf")
	listenAddr := fmt.Sprintf("unix:path=%s", dbus.EscapeBusAddressValue(socketPath))
	cfg := fmt.Sprintf(`<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN"
 "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <type>session</type>
  <listen>%s</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>
`, listenAddr)
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(daemon, "--config-file="+cfgPath, "--nofork", "--print-address=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("dbus-daemon did not print address: %v", err)
	}
	return strings.TrimSpace(line)
}

type fakeSecretService struct {
	alias    dbus.ObjectPath
	aliasErr *dbus.Error
}

func (f *fakeSecretService) ReadAlias(name string) (dbus.ObjectPath, *dbus.Error) {
	if f.aliasErr != nil {
		return "", f.aliasErr
	}
	if name == "default" {
		return f.alias, nil
	}
	return "/", nil
}

func exportFakeSecretService(t *testing.T, addr string, alias dbus.ObjectPath, collections any, aliasErr *dbus.Error) {
	t.Helper()
	conn, err := dbus.Connect(addr)
	if err != nil {
		t.Fatalf("connect fake service: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	svc := &fakeSecretService{alias: alias, aliasErr: aliasErr}
	if err := conn.Export(svc, secretServicePath, secretServiceInterface); err != nil {
		t.Fatalf("export service: %v", err)
	}
	propsSpec := prop.Map{
		secretServiceInterface: {
			"Collections": {Value: collections, Writable: false, Emit: prop.EmitFalse},
		},
	}
	if _, err := prop.Export(conn, secretServicePath, propsSpec); err != nil {
		t.Fatalf("export properties: %v", err)
	}
	reply, err := conn.RequestName(secretServiceName, dbus.NameFlagDoNotQueue)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("request name %s: reply=%v err=%v", secretServiceName, reply, err)
	}
}

// Headless Linux / WSL1 / WSL2 without systemd / Docker: no session D-Bus
// exists at all. NewStore must skip the keychain cleanly and persist secrets
// in the 0600 fallback file across fresh stores.
func TestUnixNewStoreFallsBackWithoutSessionBus(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	withRuntimeDir(t, filepath.Join(t.TempDir(), "missing-runtime"))

	state, err := probeUnixKeychain()
	if state != keychainUnavailable || err != nil {
		t.Fatalf("probeUnixKeychain() = (%v, %v), want (unavailable, nil)", state, err)
	}

	dir := t.TempDir()
	s := NewStore(dir, testService)
	backend, err := s.Save("code.example.com:pat", "my-token")
	if err != nil || backend != BackendFile {
		t.Fatalf("Save() = (%q, %v), want (%q, nil)", backend, err, BackendFile)
	}
	fresh := NewStore(dir, testService)
	l := fresh.Lookup("code.example.com:pat")
	if l.Keychain != Skipped || l.File != Hit || l.Secret != "my-token" || l.Err() != nil {
		t.Fatalf("Lookup() = %+v, err=%v; want Skipped/Hit", l, l.Err())
	}
	if _, err := fresh.Load("absent:pat"); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("Load(absent) = %v, want ErrSecretNotFound", err)
	}
	if err := fresh.Delete("code.example.com:pat"); err != nil {
		t.Fatalf("Delete() = %v, want nil", err)
	}
	if _, err := fresh.Load("code.example.com:pat"); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("Load() after Delete = %v, want ErrSecretNotFound", err)
	}
}

// WSL2 with systemd / Ubuntu Server: a session D-Bus is running, but no
// org.freedesktop.secrets provider is installed or activatable.
func TestUnixProbeWithoutSecretServiceProvider(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "bus")
	addr := startSessionBus(t, sock)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", addr)
	withRuntimeDir(t, filepath.Join(t.TempDir(), "unused"))

	state, err := probeUnixKeychain()
	if state != keychainUnavailable || err != nil {
		t.Fatalf("probeUnixKeychain() = (%v, %v), want (unavailable, nil)", state, err)
	}

	dir := t.TempDir()
	s := NewStore(dir, testService)
	backend, err := s.Save("code.example.com:pat", "wsl-token")
	if err != nil || backend != BackendFile {
		t.Fatalf("Save() = (%q, %v), want (%q, nil)", backend, err, BackendFile)
	}
	if got, err := NewStore(dir, testService).Load("code.example.com:pat"); err != nil || got != "wsl-token" {
		t.Fatalf("Load() = (%q, %v), want wsl-token", got, err)
	}
}

// WSL2 / headless Linux with gnome-keyring installed as a transitive package
// dependency, but no login collection and no default alias initialized.
func TestUnixProbeSecretServiceCollections(t *testing.T) {
	cases := []struct {
		name        string
		alias       dbus.ObjectPath
		collections any
		aliasErr    *dbus.Error
		want        keychainState
	}{
		{
			name:        "no collections",
			alias:       "/",
			collections: []dbus.ObjectPath{},
			want:        keychainUnavailable,
		},
		{
			name:        "no login or default collection",
			alias:       "/",
			collections: []dbus.ObjectPath{"/org/freedesktop/secrets/collection/session"},
			want:        keychainUnavailable,
		},
		{
			name:        "default alias present",
			alias:       "/org/freedesktop/secrets/collection/kdewallet",
			collections: []dbus.ObjectPath{"/org/freedesktop/secrets/collection/kdewallet"},
			want:        keychainAvailable,
		},
		{
			name:        "unaliased login collection present",
			alias:       "/",
			collections: []dbus.ObjectPath{loginCollectionPath},
			want:        keychainAvailable,
		},
		{
			name:        "login collection without ReadAlias",
			aliasErr:    dbus.NewError("org.freedesktop.DBus.Error.UnknownMethod", nil),
			collections: []dbus.ObjectPath{loginCollectionPath},
			want:        keychainAvailable,
		},
		{
			name:        "unknown default without login",
			aliasErr:    dbus.NewError("org.freedesktop.DBus.Error.UnknownMethod", nil),
			collections: []dbus.ObjectPath{},
			want:        keychainInaccessible,
		},
		{
			name:        "invalid collection type",
			alias:       "/",
			collections: []string{string(loginCollectionPath)},
			want:        keychainInaccessible,
		},
		{
			name:        "invalid collection type despite default alias",
			alias:       loginCollectionPath,
			collections: []string{string(loginCollectionPath)},
			want:        keychainInaccessible,
		},
		{
			name:        "access denied by D-Bus policy",
			alias:       "/",
			collections: []dbus.ObjectPath{loginCollectionPath},
			aliasErr:    dbus.NewError("org.freedesktop.DBus.Error.AccessDenied", []any{"denied"}),
			want:        keychainInaccessible,
		},
	}

	// Keep subtest names out of the Unix socket path. Long names can
	// exceed the platform limit before dbus-daemon even starts.
	socketDir := t.TempDir()
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sock := filepath.Join(socketDir, fmt.Sprintf("bus-%d", i))
			addr := startSessionBus(t, sock)
			exportFakeSecretService(t, addr, tc.alias, tc.collections, tc.aliasErr)
			t.Setenv("DBUS_SESSION_BUS_ADDRESS", addr)
			withRuntimeDir(t, filepath.Join(t.TempDir(), "unused"))

			state, err := probeUnixKeychain()
			if state != tc.want {
				t.Fatalf("probeUnixKeychain() = (%v, %v), want %v", state, err, tc.want)
			}
			if (state == keychainInaccessible) != (err != nil) {
				t.Fatalf("state=%v err=%v", state, err)
			}
			s := NewStore(t.TempDir(), testService)
			switch state {
			case keychainUnavailable:
				if backend, err := s.Save("account", "token"); backend != BackendFile || err != nil {
					t.Fatalf("headless save: %q, %v", backend, err)
				}
				if got, err := NewStore(s.dir, testService).Load("account"); got != "token" || err != nil {
					t.Fatal("fresh session could not read fallback")
				}
				if err := NewStore(s.dir, testService).Delete("account"); err != nil {
					t.Fatal(err)
				}
			case keychainInaccessible:
				var access *StoreAccessError
				if backend, err := s.Save("account", "token"); backend != "" || !errors.As(err, &access) {
					t.Fatalf("ambiguous probe allowed save: %q, %v", backend, err)
				}
				if _, err := os.Stat(s.credentialsPath()); !os.IsNotExist(err) {
					t.Fatalf("unexpected file fallback: %v", err)
				}
			}
		})
	}
}

// Session bus discovery via /run/user/<uid>/bus and /run/user/<uid>/dbus-session
// when DBUS_SESSION_BUS_ADDRESS is unset (including autolaunch:).
func TestUnixProbeDiscoversRuntimeBus(t *testing.T) {
	t.Run("runtime bus socket", func(t *testing.T) {
		rt := t.TempDir()
		addr := startSessionBus(t, filepath.Join(rt, "bus"))
		exportFakeSecretService(t, addr, "/org/freedesktop/secrets/collection/login", []dbus.ObjectPath{loginCollectionPath}, nil)
		t.Setenv("DBUS_SESSION_BUS_ADDRESS", "autolaunch:")
		withRuntimeDir(t, rt)

		state, err := probeUnixKeychain()
		if state != keychainAvailable || err != nil {
			t.Fatalf("probeUnixKeychain() = (%v, %v), want (available, nil)", state, err)
		}
	})

	t.Run("runtime dbus-session file", func(t *testing.T) {
		rt := t.TempDir()
		sock := filepath.Join(t.TempDir(), "bus")
		addr := startSessionBus(t, sock)
		exportFakeSecretService(t, addr, "/org/freedesktop/secrets/collection/login", []dbus.ObjectPath{loginCollectionPath}, nil)
		if err := os.WriteFile(filepath.Join(rt, "dbus-session"), []byte("DBUS_SESSION_BUS_ADDRESS="+addr+"\nDBUS_SESSION_BUS_PID=999\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
		withRuntimeDir(t, rt)

		state, err := probeUnixKeychain()
		if state != keychainAvailable || err != nil {
			t.Fatalf("probeUnixKeychain() = (%v, %v), want (available, nil)", state, err)
		}
	})
}

// A sandboxed process on a desktop Linux host may inherit
// DBUS_SESSION_BUS_ADDRESS without access to the host socket. That must report
// keychainInaccessible (StoreAccessError) rather than silently fall back to the
// file and shadow an existing keychain credential.
func TestUnixProbeUnreachableConfiguredBusIsInaccessible(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "blocked-bus"))
	withRuntimeDir(t, filepath.Join(t.TempDir(), "unused"))

	state, err := probeUnixKeychain()
	if state != keychainInaccessible || err == nil {
		t.Fatalf("probeUnixKeychain() = (%v, %v), want (inaccessible, non-nil)", state, err)
	}

	dir := t.TempDir()
	s := NewStore(dir, testService)
	var access *StoreAccessError
	if backend, err := s.Save("host:pat", "secret"); backend != "" || !errors.As(err, &access) {
		t.Fatalf("Save() = (%q, %v), want StoreAccessError", backend, err)
	}
	if _, statErr := os.Stat(s.credentialsPath()); !os.IsNotExist(statErr) {
		t.Fatalf("Save() wrote fallback file despite unreachable configured bus: %v", statErr)
	}
	if _, err := s.Load("host:pat"); !errors.As(err, &access) {
		t.Fatalf("Load() = %v, want StoreAccessError", err)
	}
}

func TestUnixProbePermissionDeniedRuntimeDirIsInaccessible(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores POSIX directory permission bits")
	}
	rt := t.TempDir()
	if err := os.Chmod(rt, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(rt, 0o700) })

	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	withRuntimeDir(t, rt)

	state, err := probeUnixKeychain()
	if state != keychainInaccessible || err == nil {
		t.Fatalf("probeUnixKeychain() = (%v, %v), want (inaccessible, non-nil)", state, err)
	}
}

// Probing without a session bus must never invoke dbus-launch, which would
// otherwise leak an orphan dbus-daemon on every CLI invocation whenever
// dbus-x11 is installed.
func TestUnixProbeNeverRunsDbusLaunch(t *testing.T) {
	binDir := t.TempDir()
	marker := filepath.Join(binDir, "ran")
	script := filepath.Join(binDir, "dbus-launch")
	body := fmt.Sprintf("#!/bin/sh\necho ran > %q\nexit 1\n", marker)
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	withRuntimeDir(t, filepath.Join(t.TempDir(), "missing-runtime"))

	s := NewStore(t.TempDir(), testService)
	if backend, err := s.Save("host:pat", "tok"); err != nil || backend != BackendFile {
		t.Fatalf("Save() = (%q, %v), want (%q, nil)", backend, err, BackendFile)
	}
	if _, err := s.Load("host:pat"); err != nil {
		t.Fatalf("Load() = %v", err)
	}
	if err := s.Delete("host:pat"); err != nil {
		t.Fatalf("Delete() = %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("dbus-launch was executed despite no session bus being present")
	}
}
