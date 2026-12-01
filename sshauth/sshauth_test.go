package sshauth

import (
	"crypto/rand"
	"crypto/rsa"
	"net"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// RSA keys held by ssh-agent come back without their crypto key; they must
// still be accepted and sign with SHA-512.
func TestAgentRSAKey(t *testing.T) {
	priv, _ := rsa.GenerateKey(rand.Reader, 2048)
	ring := agent.NewKeyring()
	ring.Add(agent.AddedKey{PrivateKey: priv})
	a, b := net.Pipe()
	go agent.ServeAgent(ring, b)
	signers, err := agent.NewClient(a).Signers()
	if err != nil || len(signers) != 1 {
		t.Fatal(err)
	}
	if err := Allowed(signers[0].PublicKey()); err != nil {
		t.Fatalf("agent RSA key refused: %v", err)
	}
	sig, err := Sign(rand.Reader, signers[0], "h", "c")
	if err != nil || sig.Format != ssh.KeyAlgoRSASHA512 {
		t.Fatalf("sign: %v %v", err, sig)
	}
	if err := Verify(signers[0].PublicKey(), "h", "c", sig); err != nil {
		t.Fatal(err)
	}
	if Verify(signers[0].PublicKey(), "other", "c", sig) == nil {
		t.Fatal("signature verified for another host")
	}
}
