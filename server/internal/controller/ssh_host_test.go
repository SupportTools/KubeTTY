package controller

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestNewSSHHostKey_SignedHostCertForAlias(t *testing.T) {
	_, caPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := ssh.NewSignerFromKey(caPriv)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	privPEM, certLine, err := NewSSHHostKey(ca, "Alpha_1", 24*time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}

	signer, err := ssh.ParsePrivateKey(privPEM)
	if err != nil {
		t.Fatalf("private key does not parse: %v", err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(certLine)
	if err != nil {
		t.Fatal(err)
	}
	cert, ok := pub.(*ssh.Certificate)
	if !ok {
		t.Fatalf("got %T, want *ssh.Certificate", pub)
	}
	if string(cert.Key.Marshal()) != string(signer.PublicKey().Marshal()) {
		t.Fatal("certificate is not for the generated key")
	}
	checker := ssh.CertChecker{
		IsHostAuthority: func(auth ssh.PublicKey, _ string) bool {
			return string(auth.Marshal()) == string(ca.PublicKey().Marshal())
		},
		Clock: func() time.Time { return now },
	}
	if err := checker.CheckCert("alpha-1.kubetty", cert); err != nil {
		t.Fatalf("host cert rejected for its alias: %v", err)
	}
	if err := checker.CheckCert("beta.kubetty", cert); err == nil {
		t.Fatal("host cert accepted for another project's alias")
	}
}

func TestBuildDeployment_MountsOptionalSSHHostSecret(t *testing.T) {
	p := testProject("alpha")
	cfg := testConfig()
	d := BuildDeployment(p, cfg, "")

	var found bool
	for _, v := range d.Spec.Template.Spec.Volumes {
		if v.Name != "ssh-host" {
			continue
		}
		found = true
		s := v.Secret
		if s == nil || s.SecretName != cfg.SSHHostSecretName(p.Name) || s.Optional == nil || !*s.Optional || *s.DefaultMode != 0o440 {
			t.Fatalf("unexpected ssh-host volume: %+v", v)
		}
	}
	if !found {
		t.Fatal("ssh-host volume missing")
	}
	for _, c := range d.Spec.Template.Spec.Containers {
		if c.Name != "kubetty" {
			continue
		}
		for _, m := range c.VolumeMounts {
			if m.Name == "ssh-host" && m.MountPath == sshHostMountPath && m.ReadOnly {
				return
			}
		}
	}
	t.Fatal("kubetty container does not mount ssh-host read-only")
}
