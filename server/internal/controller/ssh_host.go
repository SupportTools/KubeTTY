package controller

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/supporttools/KubeTTY/server/internal/projects"
	"golang.org/x/crypto/ssh"
)

const sshHostMountPath = "/etc/kubetty/ssh-host"

// SSHHostSecretName returns the name of the Secret holding the project's sshd host key.
func (c ResourceConfig) SSHHostSecretName(projectName string) string {
	return fmt.Sprintf("%s-ssh-host", c.ResourceName(projectName))
}

// SSHHostAlias is the name the CLI pins with HostKeyAlias and the host cert's principal.
func SSHHostAlias(projectName string) string {
	return SanitizeName(projectName) + ".kubetty"
}

// NewSSHHostKey returns an OpenSSH private key and a host certificate signed by hostCA.
func NewSSHHostKey(hostCA ssh.Signer, projectName string, validity time.Duration, now time.Time) (privateKey, cert []byte, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	block, err := ssh.MarshalPrivateKey(priv, projectName)
	if err != nil {
		return nil, nil, err
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return nil, nil, err
	}
	var serial [8]byte
	if _, err := rand.Read(serial[:]); err != nil {
		return nil, nil, err
	}
	c := &ssh.Certificate{
		Key:             sshPub,
		Serial:          binary.BigEndian.Uint64(serial[:]),
		CertType:        ssh.HostCert,
		KeyId:           projectName,
		ValidPrincipals: []string{SSHHostAlias(projectName)},
		ValidAfter:      uint64(now.Add(-time.Minute).Unix()),
		ValidBefore:     uint64(now.Add(validity).Unix()),
	}
	if err := c.SignCert(rand.Reader, hostCA); err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(block), ssh.MarshalAuthorizedKey(c), nil
}

// BuildSSHHostSecret stores the host key, its certificate and the user CA that sshd trusts.
func BuildSSHHostSecret(p *projects.Project, cfg ResourceConfig, privateKey, cert, userCA []byte) *corev1.Secret {
	return &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      cfg.SSHHostSecretName(p.Name),
			Namespace: cfg.Namespace,
			Labels:    projectLabels(p, cfg),
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"ssh_host_ed25519_key":          privateKey,
			"ssh_host_ed25519_key-cert.pub": cert,
			"user_ca.pub":                   userCA,
		},
	}
}

// sshHostVolume is optional, so pods start without it and the entrypoint skips sshd.
// Mode 0440 lets uid 1000 read it through supplemental group 0 while root stays the owner, which sshd accepts.
func sshHostVolume(p *projects.Project, cfg ResourceConfig) corev1.Volume {
	optional := true
	mode := int32(0o440)
	return corev1.Volume{
		Name: "ssh-host",
		VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName:  cfg.SSHHostSecretName(p.Name),
			Optional:    &optional,
			DefaultMode: &mode,
		}},
	}
}
