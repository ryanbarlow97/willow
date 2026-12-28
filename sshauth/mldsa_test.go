package sshauth

import (
	"bytes"
	"crypto/mldsa"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"os"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// testdata holds a public key made by OpenSSH 10.6p2 with
// `ssh-keygen -t mldsa44-ed25519`, and what `ssh-keygen -Y sign -n
// willow-login@v1` wrote for the message of a sign-in to willow.example.com
// with the challenge "test-challenge".
func openSSHHybrid(t *testing.T) (string, *ssh.Signature) {
	t.Helper()
	line, err := os.ReadFile("testdata/mldsa44-ed25519.pub")
	if err != nil {
		t.Fatal(err)
	}
	armored, err := os.ReadFile("testdata/mldsa44-ed25519.sig")
	if err != nil {
		t.Fatal(err)
	}
	b64 := strings.NewReplacer("-----BEGIN SSH SIGNATURE-----", "", "-----END SSH SIGNATURE-----", "", "\n", "").Replace(string(armored))
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatal(err)
	}
	var sshsig struct {
		Version                              uint32
		PublicKey, Namespace, Reserved, Hash string
		Signature                            []byte
	}
	if err := ssh.Unmarshal(bytes.TrimPrefix(raw, []byte("SSHSIG")), &sshsig); err != nil {
		t.Fatal(err)
	}
	var sig ssh.Signature
	if err := ssh.Unmarshal(sshsig.Signature, &sig); err != nil {
		t.Fatal(err)
	}
	return string(line), &sig
}

func TestOpenSSHHybridKey(t *testing.T) {
	line, sig := openSSHHybrid(t)
	pub, comment, err := ParseNewPublicKey(line)
	if err != nil || comment != "test" {
		t.Fatalf("parse: %v, comment %q", err, comment)
	}
	// The fingerprint `ssh-keygen -l` prints for the key.
	if fp := ssh.FingerprintSHA256(pub); fp != "SHA256:WnIeaoYTrKZj+qzauTWV8YaA6OTYe/a7RBI+UHeCub4" {
		t.Fatalf("fingerprint %s", fp)
	}
	if got := MarshalPublicKey(pub); got+" test" != strings.TrimSpace(line) {
		t.Fatalf("the key does not marshal to the line it was parsed from:\n%s", got)
	}
	if KindLabel(pub.Type()) != "ML-DSA and Ed25519" {
		t.Fatalf("label %q", KindLabel(pub.Type()))
	}
	if err := Verify(pub, "willow.example.com", "test-challenge", sig); err != nil {
		t.Fatalf("OpenSSH's signature: %v", err)
	}
	if Verify(pub, "other.example.com", "test-challenge", sig) == nil {
		t.Fatal("signature verified for another host")
	}
	// Each half must verify: the ML-DSA signature comes first, the Ed25519
	// signature is the last 64 bytes.
	for name, i := range map[string]int{"ML-DSA": 0, "Ed25519": len(sig.Blob) - 1} {
		bad := &ssh.Signature{Format: sig.Format, Blob: bytes.Clone(sig.Blob)}
		bad.Blob[i] ^= 1
		if Verify(pub, "willow.example.com", "test-challenge", bad) == nil {
			t.Fatalf("signature verified with a changed %s half", name)
		}
	}
	if Verify(pub, "willow.example.com", "test-challenge", &ssh.Signature{Format: sig.Format, Blob: sig.Blob[:mldsa.MLDSA44SignatureSize]}) == nil {
		t.Fatal("signature verified without its Ed25519 half")
	}
	if Verify(pub, "willow.example.com", "test-challenge", &ssh.Signature{Format: sig.Format, Blob: sig.Blob, Rest: []byte{0}}) == nil {
		t.Fatal("signature verified with bytes after it")
	}
	if _, _, err := ParsePublicKey(line[:len(line)/2]); err == nil {
		t.Fatal("parsed a truncated key")
	}
}

func TestMLDSAKey(t *testing.T) {
	priv, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pub, _, err := ParseNewPublicKey(MarshalPublicKey(signer.PublicKey()))
	if err != nil {
		t.Fatalf("ML-DSA key refused: %v", err)
	}
	sig, err := Sign(rand.Reader, signer, "h", "c")
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(pub, "h", "c", sig); err != nil {
		t.Fatal(err)
	}
	if Verify(pub, "h", "other", sig) == nil {
		t.Fatal("signature verified for another challenge")
	}
	if Verify(pub, "h", "c", &ssh.Signature{Format: sig.Format, Blob: sig.Blob, Rest: []byte{0}}) == nil {
		t.Fatal("signature verified with bytes after it")
	}
}

// TestCompositeKeyFileAndCert checks that OpenSSH's ssh-mldsa44-ed25519 key
// files can sign in directly and that composite certificates are refused as
// certificates.
func TestCompositeKeyFileAndCert(t *testing.T) {
	priv, err := ssh.GenerateCompositeKey(KeyAlgoMLDSA44Ed25519)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(pem.EncodeToMemory(block))
	if err != nil {
		t.Fatalf("parse private key: %v", err)
	}
	pub, _, err := ParseNewPublicKey(MarshalPublicKey(signer.PublicKey()))
	if err != nil {
		t.Fatalf("parse public key: %v", err)
	}
	sig, err := Sign(rand.Reader, signer, "h", "c")
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(pub, "h", "c", sig); err != nil {
		t.Fatal(err)
	}
	cert := &ssh.Certificate{
		Key:             pub,
		CertType:        ssh.UserCert,
		ValidPrincipals: []string{"alice"},
		ValidBefore:     ssh.CertTimeInfinity,
	}
	if err := cert.SignCert(rand.Reader, signer); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ParseNewPublicKey(MarshalPublicKey(cert)); err == nil || !strings.Contains(err.Error(), "certificates are not accepted") {
		t.Fatalf("composite certificate: %v", err)
	}
}
