//go:build (dragonfly && cgo) || (freebsd && cgo) || linux || netbsd || openbsd

package credstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	dbus "github.com/godbus/dbus/v5"
)

const (
	secretServiceName      = "org.freedesktop.secrets"
	secretServicePath      = dbus.ObjectPath("/org/freedesktop/secrets")
	secretServiceInterface = "org.freedesktop.Secret.Service"
	loginCollectionPath    = dbus.ObjectPath("/org/freedesktop/secrets/collection/login")
	dbusServiceUnknown     = "org.freedesktop.DBus.Error.ServiceUnknown"
	dbusUnknownMethod      = "org.freedesktop.DBus.Error.UnknownMethod"
	dbusProbeTimeout       = 3 * time.Second
)

// runtimeDir returns the user's runtime directory matching godbus's session
// bus discovery. A var so tests can substitute a temporary directory.
var runtimeDir = func() string {
	return filepath.Join("/run/user", strconv.Itoa(os.Getuid()))
}

// probeKeychain reports whether this Unix session has a usable Freedesktop
// Secret Service (org.freedesktop.secrets) with a login or default collection.
//
// Unlike macOS and Windows, Linux hosts (WSL, containers, CI runners, cloud
// VMs, headless SSH servers) frequently have no Secret Service daemon at all.
// Probing without calling dbus-launch avoids leaking orphan dbus-daemon
// processes and distinguishes:
//   - keychainUnavailable: no session D-Bus is configured or present, the bus
//     neither owns nor can activate org.freedesktop.secrets, or the service
//     reports neither a login collection nor a default alias (safe to use the
//     0600 file fallback);
//   - keychainAvailable: org.freedesktop.secrets exposes a login or default
//     collection (even if currently locked — go-keyring's error handling
//     protects locked keychains from silent fallback);
//   - keychainInaccessible: a session D-Bus address is configured or a runtime
//     bus socket exists, but connecting or querying org.freedesktop.secrets
//     failed (for example, a sandbox blocking the bus socket or denying D-Bus
//     policy), so Store must report StoreAccessError rather than shadow an
//     existing keychain credential.
var probeKeychain = probeUnixKeychain

func probeUnixKeychain() (keychainState, error) {
	addr, found, err := sessionBusAddress()
	if err != nil {
		return keychainInaccessible, err
	}
	if !found {
		return keychainUnavailable, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), dbusProbeTimeout)
	defer cancel()

	conn, err := dbus.Connect(addr, dbus.WithContext(ctx))
	if err != nil {
		return keychainInaccessible, err
	}
	defer conn.Close()

	var hasOwner bool
	if err := conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.NameHasOwner", 0, secretServiceName).Store(&hasOwner); err != nil {
		return keychainInaccessible, err
	}
	if !hasOwner {
		var activatable []string
		if err := conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.ListActivatableNames", 0).Store(&activatable); err != nil {
			return keychainInaccessible, err
		}
		if !slices.Contains(activatable, secretServiceName) {
			return keychainUnavailable, nil
		}
	}

	svc := conn.Object(secretServiceName, secretServicePath)

	var alias dbus.ObjectPath
	aliasErr := svc.CallWithContext(ctx, secretServiceInterface+".ReadAlias", 0, "default").Store(&alias)
	if aliasErr != nil {
		if isDBusError(aliasErr, dbusServiceUnknown) {
			return keychainUnavailable, nil
		}
		// Some providers expose login directly and do not implement ReadAlias.
		if !isDBusError(aliasErr, dbusUnknownMethod) {
			return keychainInaccessible, aliasErr
		}
	} else if !alias.IsValid() {
		return keychainInaccessible, errors.New("invalid Secret Service default alias")
	}

	// go-keyring checks Collections even with a default alias and expects
	// an array of object paths. A malformed reply cannot establish absence.
	var prop dbus.Variant
	if err := svc.CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, secretServiceInterface, "Collections").Store(&prop); err != nil {
		return keychainInaccessible, err
	}
	paths, ok := prop.Value().([]dbus.ObjectPath)
	if !ok {
		return keychainInaccessible, errors.New("invalid Secret Service Collections property")
	}
	if slices.Contains(paths, loginCollectionPath) {
		return keychainAvailable, nil
	}
	if aliasErr != nil {
		return keychainInaccessible, aliasErr
	}
	if alias != "/" {
		return keychainAvailable, nil
	}
	return keychainUnavailable, nil
}

// sessionBusAddress resolves an existing session D-Bus address without running
// dbus-launch. It returns ("", false, nil) when no session bus is configured
// or present, ("", false, err) when runtime-dir inspection itself failed (for
// example EACCES), and (addr, true, nil) when an address was found.
func sessionBusAddress() (string, bool, error) {
	if addr := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); addr != "" && addr != "autolaunch:" {
		return addr, true, nil
	}
	dir := runtimeDir()
	if dir == "" {
		return "", false, nil
	}
	busPath := filepath.Join(dir, "bus")
	if _, err := os.Stat(busPath); err == nil {
		return fmt.Sprintf("unix:path=%s", dbus.EscapeBusAddressValue(busPath)), true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	sessionFile := filepath.Join(dir, "dbus-session")
	data, err := os.ReadFile(sessionFile)
	if err == nil {
		if rest, ok := strings.CutPrefix(string(data), "DBUS_SESSION_BUS_ADDRESS="); ok {
			line := strings.TrimRight(strings.SplitN(rest, "\n", 2)[0], "\r")
			if line != "" && line != "autolaunch:" {
				return line, true, nil
			}
		}
		return "", false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	return "", false, nil
}

func isDBusError(err error, name string) bool {
	var de dbus.Error
	return errors.As(err, &de) && de.Name == name
}
