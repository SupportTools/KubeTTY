package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/crypto/ssh"
)

const (
	hostSuffix  = ".kubetty"
	keyFileName = "id_ed25519"
)

var projectNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

type config struct {
	Server string `json:"server"`
}

func configDir(home string) string {
	if d := os.Getenv("KUBETTY_CONFIG_DIR"); d != "" {
		return d
	}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "kubetty")
	}
	return filepath.Join(home, ".config", "kubetty")
}

func (a *app) loadConfig() (config, error) {
	var c config
	b, err := os.ReadFile(filepath.Join(a.dir, "config.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("read %s: %w", filepath.Join(a.dir, "config.json"), err)
	}
	return c, nil
}

func (a *app) saveConfig(c config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(a.dir, "config.json"), append(b, '\n'), 0o600)
}

// writeFileAtomic replaces path in one rename, so concurrent readers see the old or the new file, never a torn one.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if tmp != "" {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	tmp = ""
	return nil
}

func (a *app) keyPath() string {
	return filepath.Join(a.dir, keyFileName)
}

func (a *app) certPath(project string) string {
	return filepath.Join(a.dir, "certs", project+"-cert.pub")
}

// ensureKey creates the device's ed25519 key pair once; ssh, rsync and VS Code need it as a file.
func (a *app) ensureKey() error {
	if _, err := os.Stat(a.keyPath()); err == nil {
		return nil
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	block, err := ssh.MarshalPrivateKey(priv, "kubetty")
	if err != nil {
		return err
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(a.keyPath(), pem.EncodeToMemory(block), 0o600); err != nil {
		return err
	}
	return writeFileAtomic(a.keyPath()+".pub", ssh.MarshalAuthorizedKey(sshPub), 0o644)
}

func (a *app) publicKey() (ssh.PublicKey, error) {
	b, err := os.ReadFile(a.keyPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("no SSH key for this device, run kubetty login")
	}
	if err != nil {
		return nil, err
	}
	signer, err := ssh.ParsePrivateKey(b)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", a.keyPath(), err)
	}
	return signer.PublicKey(), nil
}

func parseProject(arg string) (string, error) {
	p := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(arg)), hostSuffix)
	if len(p) > 63 || !projectNamePattern.MatchString(p) {
		return "", usageError{fmt.Sprintf("invalid project name %q", arg)}
	}
	return p, nil
}
