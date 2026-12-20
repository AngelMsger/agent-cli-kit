//go:build !darwin && !windows && !((dragonfly && cgo) || (freebsd && cgo) || linux || netbsd || openbsd)

package credstore

// probeKeychain reports unavailable on platforms where go-keyring has no OS
// keychain implementation (ErrUnsupportedPlatform), routing straight to the
// protected file fallback.
var probeKeychain = func() (keychainState, error) { return keychainUnavailable, nil }
