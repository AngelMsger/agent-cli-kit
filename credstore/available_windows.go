//go:build windows

package credstore

// probeKeychain always reports available on Windows: Windows Credential
// Manager is built into the OS and reports missing accounts cleanly via
// ERROR_NOT_FOUND, so the store attempts it directly.
var probeKeychain = func() (keychainState, error) { return keychainAvailable, nil }
