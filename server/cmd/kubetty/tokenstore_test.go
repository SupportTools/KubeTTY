package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

var keyringNotFound = keyring.ErrNotFound

const (
	serverA = "https://kubetty.example.com"
	serverB = "https://kubetty-dev.example.com"
)

func newStore(t *testing.T, kr secretStore) (*tokenStore, *bytes.Buffer) {
	t.Helper()
	var warn bytes.Buffer
	return &tokenStore{keyring: kr, file: filepath.Join(t.TempDir(), "token"), warn: &warn}, &warn
}

func TestTokenStoreUsesKeychain(t *testing.T) {
	kr := newFakeKeyring()
	s, warn := newStore(t, kr)

	require.NoError(t, s.Save(serverA, "tok-a"))

	require.Equal(t, "tok-a", kr.secrets[keyringService+"/"+serverA])
	require.NoFileExists(t, s.file)
	require.Empty(t, warn.String())
	token, source, err := s.Load(serverA)
	require.NoError(t, err)
	require.Equal(t, "tok-a", token)
	require.Equal(t, "system keychain", source)
}

func TestTokenStoreFallsBackToFileWhenKeychainFails(t *testing.T) {
	kr := newFakeKeyring()
	kr.setErr = errors.New("org.freedesktop.secrets was not provided")
	s, warn := newStore(t, kr)

	require.NoError(t, s.Save(serverA, "tok-a"))

	require.Contains(t, warn.String(), "system keychain unavailable")
	require.Contains(t, warn.String(), s.file)
	fi, err := os.Stat(s.file)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	token, source, err := s.Load(serverA)
	require.NoError(t, err)
	require.Equal(t, "tok-a", token)
	require.Equal(t, s.file, source)
}

func TestTokenStoreFileOnly(t *testing.T) {
	t.Setenv("KUBETTY_TOKEN_STORE", "file")
	var warn bytes.Buffer
	s := newTokenStore(t.TempDir(), &warn)
	require.Nil(t, s.keyring)

	require.NoError(t, s.Save(serverA, "tok-a"))
	require.NoError(t, s.Save(serverB, "tok-b"))

	require.Empty(t, warn.String())
	a, _, err := s.Load(serverA)
	require.NoError(t, err)
	b, _, err := s.Load(serverB)
	require.NoError(t, err)
	require.Equal(t, []string{"tok-a", "tok-b"}, []string{a, b})
}

func TestTokenStoreKeychainSaveRemovesStaleFileCopy(t *testing.T) {
	kr := newFakeKeyring()
	kr.setErr = errors.New("locked")
	s, _ := newStore(t, kr)
	require.NoError(t, s.Save(serverA, "old"))
	require.NoError(t, s.Save(serverB, "other"))

	kr.setErr = nil
	require.NoError(t, s.Save(serverA, "new"))

	tokens, err := s.readFile()
	require.NoError(t, err)
	require.Equal(t, map[string]string{serverB: "other"}, tokens)
	token, source, err := s.Load(serverA)
	require.NoError(t, err)
	require.Equal(t, "new", token)
	require.Equal(t, "system keychain", source)
}

func TestTokenStoreKeepsServersApart(t *testing.T) {
	s, _ := newStore(t, newFakeKeyring())
	require.NoError(t, s.Save(serverA, "tok-a"))

	_, _, err := s.Load(serverB)
	require.ErrorIs(t, err, errNoToken)
}

func TestTokenStoreReportsKeychainReadError(t *testing.T) {
	kr := newFakeKeyring()
	kr.getErr = errors.New("user interaction is not allowed")
	s, _ := newStore(t, kr)

	_, _, err := s.Load(serverA)

	require.ErrorContains(t, err, "user interaction is not allowed")
	require.NotErrorIs(t, err, errNoToken)
}

func TestTokenStoreReadsFileWhenKeychainIsEmpty(t *testing.T) {
	kr := newFakeKeyring()
	s, _ := newStore(t, kr)
	require.NoError(t, s.writeFile(map[string]string{serverA: "from-file"}))

	token, source, err := s.Load(serverA)

	require.NoError(t, err)
	require.Equal(t, "from-file", token)
	require.Equal(t, s.file, source)
}

// TestSystemKeychain writes to the real OS keychain; run with KUBETTY_TEST_SYSTEM_KEYCHAIN=1.
func TestSystemKeychain(t *testing.T) {
	if os.Getenv("KUBETTY_TEST_SYSTEM_KEYCHAIN") != "1" {
		t.Skip("set KUBETTY_TEST_SYSTEM_KEYCHAIN=1 to use the real keychain")
	}
	account := "kubetty-test-" + t.Name()
	kr := systemKeyring{}
	t.Cleanup(func() { _ = keyring.Delete(keyringService, account) })

	require.NoError(t, kr.Set(keyringService, account, "secret value"))
	got, err := kr.Get(keyringService, account)
	require.NoError(t, err)
	require.Equal(t, "secret value", got)
}
