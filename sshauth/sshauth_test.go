package sshauth

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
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

// TestSKEd25519Verify keeps FIDO security-key signatures working when Rest
// carries flags and counter, while still refusing bytes after them.
func TestSKEd25519Verify(t *testing.T) {
	pubRaw, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	wire := ssh.Marshal(struct {
		Name        string
		KeyBytes    []byte
		Application string
	}{ssh.KeyAlgoSKED25519, pubRaw, "ssh:"})
	pub, err := ssh.ParsePublicKey(wire)
	if err != nil {
		t.Fatal(err)
	}
	appHash := sha256.Sum256([]byte("ssh:"))
	dataHash := sha256.Sum256(signedData(message("h", "c")))
	payload := ssh.Marshal(struct {
		AppDigest  []byte `ssh:"rest"`
		Flags      byte
		Counter    uint32
		DataDigest []byte `ssh:"rest"`
	}{appHash[:], 0x01, 1, dataHash[:]})
	rest := ssh.Marshal(struct {
		Flags   byte
		Counter uint32
	}{0x01, 1})
	sig := &ssh.Signature{
		Format: ssh.KeyAlgoSKED25519,
		Blob:   ed25519.Sign(priv, payload),
		Rest:   rest,
	}
	if err := Verify(pub, "h", "c", sig); err != nil {
		t.Fatalf("SK signature refused: %v", err)
	}
	bad := &ssh.Signature{Format: sig.Format, Blob: sig.Blob, Rest: append(append([]byte(nil), rest...), 0)}
	if Verify(pub, "h", "c", bad) == nil {
		t.Fatal("SK signature verified with trailing bytes after counter")
	}
}
