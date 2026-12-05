package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/zalando/go-keyring"
)

const keyringService = "kubetty"

var errNoToken = errors.New("no device token stored")

// secretStore is the OS keychain: macOS Keychain or the Linux Secret Service.
type secretStore interface {
	Get(service, account string) (string, error)
	Set(service, account, secret string) error
}

type systemKeyring struct{}

func (systemKeyring) Get(service, account string) (string, error) {
	return keyring.Get(service, account)
}

func (systemKeyring) Set(service, account, secret string) error {
	return keyring.Set(service, account, secret)
}

// tokenStore keeps one device token per gateway URL, in the keychain when it works and in a 0600 file otherwise.
type tokenStore struct {
	keyring secretStore
	file    string
	warn    io.Writer
}

func newTokenStore(dir string, warn io.Writer) *tokenStore {
	s := &tokenStore{file: filepath.Join(dir, "token"), warn: warn}
	if os.Getenv("KUBETTY_TOKEN_STORE") != "file" {
		s.keyring = systemKeyring{}
	}
	return s
}

func (s *tokenStore) Save(account, token string) error {
	if s.keyring != nil {
		err := s.keyring.Set(keyringService, account, token)
		if err == nil {
			return s.removeFromFile(account)
		}
		fmt.Fprintf(s.warn, "kubetty: warning: system keychain unavailable (%v); storing the device token in %s (mode 0600)\n", err, s.file)
	}
	tokens, err := s.readFile()
	if err != nil {
		return err
	}
	tokens[account] = token
	return s.writeFile(tokens)
}

func (s *tokenStore) Load(account string) (string, string, error) {
	var keyringErr error
	if s.keyring != nil {
		token, err := s.keyring.Get(keyringService, account)
		if err == nil && token != "" {
			return token, "system keychain", nil
		}
		if err != nil && !errors.Is(err, keyring.ErrNotFound) {
			keyringErr = err
		}
	}
	tokens, err := s.readFile()
	if err != nil {
		return "", "", err
	}
	if token := tokens[account]; token != "" {
		return token, s.file, nil
	}
	if keyringErr != nil {
		return "", "", fmt.Errorf("read the device token from the system keychain: %w", keyringErr)
	}
	return "", "", errNoToken
}

func (s *tokenStore) readFile() (map[string]string, error) {
	tokens := map[string]string{}
	b, err := os.ReadFile(s.file)
	if errors.Is(err, fs.ErrNotExist) {
		return tokens, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &tokens); err != nil {
		return nil, fmt.Errorf("read %s: %w", s.file, err)
	}
	return tokens, nil
}

func (s *tokenStore) writeFile(tokens map[string]string) error {
	b, err := json.Marshal(tokens)
	if err != nil {
		return err
	}
	return writeFileAtomic(s.file, b, 0o600)
}

func (s *tokenStore) removeFromFile(account string) error {
	tokens, err := s.readFile()
	if err != nil || tokens[account] == "" {
		return err
	}
	delete(tokens, account)
	if len(tokens) == 0 {
		return os.Remove(s.file)
	}
	return s.writeFile(tokens)
}
