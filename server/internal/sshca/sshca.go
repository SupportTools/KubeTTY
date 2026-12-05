// Package sshca signs short-lived SSH user certificates with the KubeTTY user CA.
package sshca

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"strings"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"
)

const (
	KeyFileEnv = "SSH_USER_CA_KEY_FILE"
	KeyEnv     = "SSH_USER_CA_KEY"

	principalPrefix = "kubetty-project:"
	certValidity    = 10 * time.Minute
	clockSkew       = time.Minute
)

var (
	ErrNoKey          = errors.New("sshca: no user CA key configured")
	ErrInvalidRequest = errors.New("sshca: invalid certificate request")
)

var userCertExtensions = map[string]string{
	"permit-pty":              "",
	"permit-port-forwarding":  "",
	"permit-agent-forwarding": "",
}

type CA struct {
	signer ssh.Signer
	now    func() time.Time
	rand   io.Reader
}

type UserCertRequest struct {
	PublicKey ssh.PublicKey
	User      string
	Project   string
}

func New(signer ssh.Signer) *CA {
	return &CA{signer: signer, now: time.Now, rand: rand.Reader}
}

func Parse(keyPEM []byte) (*CA, error) {
	signer, err := ssh.ParsePrivateKey(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("sshca: parse user CA key: %w", err)
	}
	return New(signer), nil
}

func LoadFile(path string) (*CA, error) {
	keyPEM, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s does not exist", ErrNoKey, path)
	}
	if err != nil {
		return nil, fmt.Errorf("sshca: read user CA key: %w", err)
	}
	return Parse(keyPEM)
}

func LoadFromEnv() (*CA, error) {
	path := strings.TrimSpace(os.Getenv(KeyFileEnv))
	inline := strings.TrimSpace(os.Getenv(KeyEnv))
	switch {
	case path != "" && inline != "":
		return nil, fmt.Errorf("sshca: set only one of %s and %s", KeyFileEnv, KeyEnv)
	case path != "":
		return LoadFile(path)
	case inline != "":
		return Parse([]byte(inline))
	default:
		return nil, ErrNoKey
	}
}

func Principal(project string) string {
	return principalPrefix + project
}

func (ca *CA) PublicKey() ssh.PublicKey {
	return ca.signer.PublicKey()
}

func (ca *CA) SignUserCert(req UserCertRequest) (*ssh.Certificate, error) {
	if err := req.validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	serial, err := randomSerial(ca.rand)
	if err != nil {
		return nil, fmt.Errorf("sshca: generate serial: %w", err)
	}
	now := ca.now()
	cert := &ssh.Certificate{
		Key:             req.PublicKey,
		Serial:          serial,
		CertType:        ssh.UserCert,
		KeyId:           req.User,
		ValidPrincipals: []string{Principal(req.Project)},
		ValidAfter:      uint64(now.Add(-clockSkew).Unix()),
		ValidBefore:     uint64(now.Add(certValidity).Unix()),
		Permissions:     ssh.Permissions{Extensions: maps.Clone(userCertExtensions)},
	}
	if err := cert.SignCert(ca.rand, ca.signer); err != nil {
		return nil, fmt.Errorf("sshca: sign user cert: %w", err)
	}
	return cert, nil
}

func (req UserCertRequest) validate() error {
	if req.PublicKey == nil {
		return errors.New("public key is required")
	}
	if _, isCert := req.PublicKey.(*ssh.Certificate); isCert {
		return errors.New("public key must be a plain key, not a certificate")
	}
	if req.PublicKey.Type() != ssh.KeyAlgoED25519 {
		return fmt.Errorf("public key type %q is not %s", req.PublicKey.Type(), ssh.KeyAlgoED25519)
	}
	if !validName(req.User) {
		return fmt.Errorf("user %q is empty or has spaces or control characters", req.User)
	}
	if !validName(req.Project) {
		return fmt.Errorf("project %q is empty or has spaces or control characters", req.Project)
	}
	return nil
}

func validName(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	})
}

// Serials stay in 1..MaxInt64 so they fit a Postgres BIGINT; KRLs can't revoke serial 0.
func randomSerial(r io.Reader) (uint64, error) {
	var b [8]byte
	for {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, err
		}
		if serial := binary.BigEndian.Uint64(b[:]) & math.MaxInt64; serial != 0 {
			return serial, nil
		}
	}
}
