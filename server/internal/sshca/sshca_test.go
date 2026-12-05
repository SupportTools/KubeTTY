package sshca

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

var signedAt = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func newTestCA(t *testing.T) *CA {
	t.Helper()
	ca, err := Parse(caKeyPEM(t))
	require.NoError(t, err)
	ca.now = func() time.Time { return signedAt }
	return ca
}

func caKeyPEM(t *testing.T) []byte {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	block, err := ssh.MarshalPrivateKey(priv, "kubetty user CA")
	require.NoError(t, err)
	return pem.EncodeToMemory(block)
}

func userPublicKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	sshPub, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)
	return sshPub
}

func request(t *testing.T) UserCertRequest {
	return UserCertRequest{PublicKey: userPublicKey(t), User: "alice", Project: "alpha"}
}

func verify(caPub ssh.PublicKey, cert *ssh.Certificate, principal string, at time.Time) error {
	checker := ssh.CertChecker{
		IsUserAuthority: func(auth ssh.PublicKey) bool {
			return bytes.Equal(auth.Marshal(), caPub.Marshal())
		},
		Clock: func() time.Time { return at },
	}
	if !checker.IsUserAuthority(cert.SignatureKey) {
		return errors.New("signed by an untrusted CA")
	}
	return checker.CheckCert(principal, cert)
}

func TestSignUserCertVerifiesAgainstCAPublicKey(t *testing.T) {
	ca := newTestCA(t)
	req := request(t)

	cert, err := ca.SignUserCert(req)
	require.NoError(t, err)

	parsed, _, _, _, err := ssh.ParseAuthorizedKey(ssh.MarshalAuthorizedKey(cert))
	require.NoError(t, err)
	wireCert, ok := parsed.(*ssh.Certificate)
	require.True(t, ok)

	require.NoError(t, verify(ca.PublicKey(), wireCert, "kubetty-project:alpha", signedAt))
	assert.Equal(t, uint32(ssh.UserCert), wireCert.CertType)
	assert.Equal(t, "alice", wireCert.KeyId)
	assert.Equal(t, req.PublicKey.Marshal(), wireCert.Key.Marshal())
}

func TestSignUserCertRejectedByAnotherCA(t *testing.T) {
	cert, err := newTestCA(t).SignUserCert(request(t))
	require.NoError(t, err)

	other := newTestCA(t)
	assert.Error(t, verify(other.PublicKey(), cert, "kubetty-project:alpha", signedAt))
}

func TestSignUserCertTamperedFails(t *testing.T) {
	ca := newTestCA(t)
	cert, err := ca.SignUserCert(request(t))
	require.NoError(t, err)

	cert.ValidPrincipals = []string{"kubetty-project:beta"}
	assert.ErrorContains(t, verify(ca.PublicKey(), cert, "kubetty-project:beta", signedAt), "signature does not verify")
}

func TestSignUserCertPrincipals(t *testing.T) {
	ca := newTestCA(t)
	cert, err := ca.SignUserCert(request(t))
	require.NoError(t, err)

	assert.Equal(t, []string{"kubetty-project:alpha"}, cert.ValidPrincipals)
	assert.NoError(t, verify(ca.PublicKey(), cert, Principal("alpha"), signedAt))
	for _, principal := range []string{"kubetty-project:beta", "alpha", "alice", "mmattox", "root"} {
		assert.Error(t, verify(ca.PublicKey(), cert, principal, signedAt), principal)
	}
}

func TestSignUserCertValidityBounds(t *testing.T) {
	ca := newTestCA(t)
	cert, err := ca.SignUserCert(request(t))
	require.NoError(t, err)

	assert.Equal(t, uint64(signedAt.Add(-time.Minute).Unix()), cert.ValidAfter)
	assert.Equal(t, uint64(signedAt.Add(10*time.Minute).Unix()), cert.ValidBefore)

	tests := []struct {
		name  string
		at    time.Time
		valid bool
	}{
		{"before skew window", signedAt.Add(-time.Minute - time.Second), false},
		{"start of skew window", signedAt.Add(-time.Minute), true},
		{"at signing", signedAt, true},
		{"last valid second", signedAt.Add(10*time.Minute - time.Second), true},
		{"at expiry", signedAt.Add(10 * time.Minute), false},
		{"an hour later", signedAt.Add(time.Hour), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := verify(ca.PublicKey(), cert, "kubetty-project:alpha", tt.at)
			if tt.valid {
				assert.NoError(t, err)
			} else {
				assert.Error(t, err)
			}
		})
	}
}

func TestSignUserCertPermissions(t *testing.T) {
	cert, err := newTestCA(t).SignUserCert(request(t))
	require.NoError(t, err)

	assert.Equal(t, map[string]string{
		"permit-pty":              "",
		"permit-port-forwarding":  "",
		"permit-agent-forwarding": "",
	}, cert.Extensions)
	assert.Empty(t, cert.CriticalOptions)
}

func TestSignUserCertSerials(t *testing.T) {
	ca := newTestCA(t)
	seen := map[uint64]bool{}
	for range 100 {
		cert, err := ca.SignUserCert(request(t))
		require.NoError(t, err)
		assert.NotZero(t, cert.Serial)
		assert.LessOrEqual(t, cert.Serial, uint64(math.MaxInt64))
		assert.False(t, seen[cert.Serial], "duplicate serial %d", cert.Serial)
		seen[cert.Serial] = true
	}
}

func TestRandomSerialSkipsZero(t *testing.T) {
	zeroThenTopBitOnly := bytes.NewReader([]byte{
		0, 0, 0, 0, 0, 0, 0, 0,
		0x80, 0, 0, 0, 0, 0, 0, 0,
		0x80, 0, 0, 0, 0, 0, 0, 7,
	})
	serial, err := randomSerial(zeroThenTopBitOnly)
	require.NoError(t, err)
	assert.Equal(t, uint64(7), serial)
}

func TestSignUserCertRejectsBadRequests(t *testing.T) {
	ca := newTestCA(t)

	ecdsaPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	ecdsaPub, err := ssh.NewPublicKey(&ecdsaPriv.PublicKey)
	require.NoError(t, err)

	existing, err := ca.SignUserCert(request(t))
	require.NoError(t, err)

	tests := []struct {
		name   string
		mutate func(*UserCertRequest)
	}{
		{"no public key", func(r *UserCertRequest) { r.PublicKey = nil }},
		{"certificate as key", func(r *UserCertRequest) { r.PublicKey = existing }},
		{"ecdsa key", func(r *UserCertRequest) { r.PublicKey = ecdsaPub }},
		{"empty user", func(r *UserCertRequest) { r.User = "" }},
		{"user with newline", func(r *UserCertRequest) { r.User = "alice\nroot" }},
		{"empty project", func(r *UserCertRequest) { r.Project = "" }},
		{"project with space", func(r *UserCertRequest) { r.Project = "alpha beta" }},
		{"project with newline", func(r *UserCertRequest) { r.Project = "alpha\nkubetty-project:beta" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := request(t)
			tt.mutate(&req)
			cert, err := ca.SignUserCert(req)
			assert.ErrorIs(t, err, ErrInvalidRequest)
			assert.Nil(t, cert)
		})
	}
}

func TestParseRejectsBadKeys(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	encrypted, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte("secret"))
	require.NoError(t, err)

	tests := map[string][]byte{
		"empty":       nil,
		"garbage":     []byte("not a key"),
		"public key":  ssh.MarshalAuthorizedKey(userPublicKey(t)),
		"passphrased": pem.EncodeToMemory(encrypted),
	}
	for name, keyPEM := range tests {
		t.Run(name, func(t *testing.T) {
			ca, err := Parse(keyPEM)
			assert.Error(t, err)
			assert.NotErrorIs(t, err, ErrNoKey)
			assert.Nil(t, ca)
		})
	}
}

func TestLoadFile(t *testing.T) {
	dir := t.TempDir()
	keyPEM := caKeyPEM(t)
	want, err := Parse(keyPEM)
	require.NoError(t, err)

	good := filepath.Join(dir, "ca")
	require.NoError(t, os.WriteFile(good, keyPEM, 0o600))
	bad := filepath.Join(dir, "bad")
	require.NoError(t, os.WriteFile(bad, []byte("not a key"), 0o600))

	ca, err := LoadFile(good)
	require.NoError(t, err)
	assert.Equal(t, want.PublicKey().Marshal(), ca.PublicKey().Marshal())

	_, err = LoadFile(filepath.Join(dir, "missing"))
	assert.ErrorIs(t, err, ErrNoKey)

	_, err = LoadFile(bad)
	assert.Error(t, err)
	assert.NotErrorIs(t, err, ErrNoKey)
}

func TestLoadFromEnv(t *testing.T) {
	keyPEM := caKeyPEM(t)
	want, err := Parse(keyPEM)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "ca")
	require.NoError(t, os.WriteFile(path, keyPEM, 0o600))

	t.Run("file", func(t *testing.T) {
		t.Setenv(KeyFileEnv, path)
		t.Setenv(KeyEnv, "")
		ca, err := LoadFromEnv()
		require.NoError(t, err)
		assert.Equal(t, want.PublicKey().Marshal(), ca.PublicKey().Marshal())
	})
	t.Run("inline", func(t *testing.T) {
		t.Setenv(KeyFileEnv, "")
		t.Setenv(KeyEnv, string(keyPEM))
		ca, err := LoadFromEnv()
		require.NoError(t, err)
		assert.Equal(t, want.PublicKey().Marshal(), ca.PublicKey().Marshal())
	})
	t.Run("neither", func(t *testing.T) {
		t.Setenv(KeyFileEnv, "")
		t.Setenv(KeyEnv, "")
		_, err := LoadFromEnv()
		assert.ErrorIs(t, err, ErrNoKey)
	})
	t.Run("both", func(t *testing.T) {
		t.Setenv(KeyFileEnv, path)
		t.Setenv(KeyEnv, string(keyPEM))
		_, err := LoadFromEnv()
		assert.Error(t, err)
		assert.NotErrorIs(t, err, ErrNoKey)
	})
	t.Run("missing file", func(t *testing.T) {
		t.Setenv(KeyFileEnv, filepath.Join(t.TempDir(), "missing"))
		t.Setenv(KeyEnv, "")
		_, err := LoadFromEnv()
		assert.ErrorIs(t, err, ErrNoKey)
	})
}
