// Package sshauth is how wlw proves to a Willow server that it holds an SSH
// key registered there for the user. The server issues a one-time challenge;
// the client signs it, bound to the server's host name, in OpenSSH's SSHSIG
// format (the format of `ssh-keygen -Y sign`) under the namespace
// "willow-login@v1". The namespace keeps a login signature from ever being
// accepted as an SSH session, git commit or any other signature, and the host
// binding, checked against the server's --public-url, stops a server the user
// signs in to from relaying the signature to another Willow server.
package sshauth

import (
	"crypto/rsa"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/crypto/ssh"
)

// Namespace is the SSHSIG namespace of Willow login signatures.
const Namespace = "willow-login@v1"

// KeyAlgoMLDSA44Ed25519 is OpenSSH's post-quantum composite key type
// (OpenSSH 10.6, `ssh-keygen -t mldsa44-ed25519`), kept as an alias for
// ssh.KeyAlgoMLDSA44Ed25519.
const KeyAlgoMLDSA44Ed25519 = ssh.KeyAlgoMLDSA44Ed25519

// MinRSABits is the smallest RSA key a server lets sign in, and
// MinNewRSABits the smallest it registers: a key registered while the
// minimum was MinRSABits still signs in.
const (
	MinRSABits    = 2048
	MinNewRSABits = 3072
)

// message is what the client signs: the host it is talking to and the
// server's challenge.
func message(host, challenge string) []byte {
	return []byte("willow-login\nhost " + strings.ToLower(host) + "\nchallenge " + challenge + "\n")
}

// signedData is the SSHSIG "to be signed" blob for message m (PROTOCOL.sshsig).
func signedData(m []byte) []byte {
	h := sha512.Sum512(m)
	blob := ssh.Marshal(struct {
		Namespace string
		Reserved  string
		Hash      string
		Digest    string
	}{Namespace, "", "sha512", string(h[:])})
	return append([]byte("SSHSIG"), blob...)
}

// Sign signs the challenge for host with signer. RSA keys sign with SHA-512,
// never SHA-1.
func Sign(rand io.Reader, signer ssh.Signer, host, challenge string) (*ssh.Signature, error) {
	data := signedData(message(host, challenge))
	if signer.PublicKey().Type() == ssh.KeyAlgoRSA {
		as, ok := signer.(ssh.AlgorithmSigner)
		if !ok {
			return nil, errors.New("this RSA key cannot make SHA-2 signatures")
		}
		return as.SignWithAlgorithm(rand, data, ssh.KeyAlgoRSASHA512)
	}
	return signer.Sign(rand, data)
}

// Verify checks a signature made by Sign.
func Verify(pub ssh.PublicKey, host, challenge string, sig *ssh.Signature) error {
	if sig == nil {
		return errors.New("missing signature")
	}
	if sig.Format == ssh.KeyAlgoRSA {
		return errors.New("SHA-1 RSA signatures are not accepted")
	}
	// Only FIDO security-key signatures carry trailing fields (flags and
	// counter) in Rest; golang.org/x/crypto/ssh ignores Rest for all other
	// key types.
	if len(sig.Rest) != 0 && pub.Type() != ssh.KeyAlgoSKED25519 && pub.Type() != ssh.KeyAlgoSKECDSA256 {
		return errors.New("signature has trailing bytes")
	}
	return pub.Verify(signedData(message(host, challenge)), sig)
}

// EncodeSignature and DecodeSignature carry a signature in JSON.
func EncodeSignature(sig *ssh.Signature) string {
	return base64.StdEncoding.EncodeToString(ssh.Marshal(sig))
}

func DecodeSignature(s string) (*ssh.Signature, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, errors.New("signature is not base64")
	}
	var sig ssh.Signature
	if err := ssh.Unmarshal(b, &sig); err != nil {
		return nil, errors.New("signature is not an SSH signature")
	}
	return &sig, nil
}

// MarshalPublicKey renders a key as one authorized_keys line without a comment.
func MarshalPublicKey(pub ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
}

// ParsePublicKey parses one authorized_keys line (an id_*.pub file) and
// checks that a server lets the key sign in. It returns the key and its
// comment.
func ParsePublicKey(line string) (ssh.PublicKey, string, error) {
	return parsePublicKey(line, MinRSABits)
}

// ParseNewPublicKey is ParsePublicKey for a key that is being registered: an
// RSA key must have at least MinNewRSABits.
func ParseNewPublicKey(line string) (ssh.PublicKey, string, error) {
	return parsePublicKey(line, MinNewRSABits)
}

func parsePublicKey(line string, minRSABits int) (ssh.PublicKey, string, error) {
	line = strings.TrimSpace(line)
	if line == "" {
		return nil, "", errors.New("paste a public key, such as the contents of ~/.ssh/id_ed25519.pub")
	}
	if strings.Contains(line, "PRIVATE KEY") {
		return nil, "", errors.New("that is a private key; paste the public key (the .pub file) and keep the private key secret")
	}
	if strings.Contains(line, "\n") {
		return nil, "", errors.New("paste exactly one public key")
	}
	pub, comment, opts, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return nil, "", errors.New("that is not an OpenSSH public key; it should start with ssh-ed25519, ecdsa-sha2-nistp256 or ssh-rsa")
	}
	if len(opts) > 0 {
		return nil, "", errors.New("remove the authorized_keys options before the key type")
	}
	if err := allowed(pub, minRSABits); err != nil {
		return nil, "", err
	}
	return pub, comment, nil
}

// Allowed reports whether a server lets a key sign in: Ed25519, ECDSA, the
// FIDO security-key variants of both, ML-DSA, OpenSSH's ML-DSA and Ed25519
// pair, and RSA of at least MinRSABits. DSA and certificates are refused.
func Allowed(pub ssh.PublicKey) error { return allowed(pub, MinRSABits) }

func allowed(pub ssh.PublicKey, minRSABits int) error {
	switch pub.Type() {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
		ssh.KeyAlgoSKED25519, ssh.KeyAlgoSKECDSA256,
		ssh.KeyAlgoMLDSA44, ssh.KeyAlgoMLDSA65, ssh.KeyAlgoMLDSA87, KeyAlgoMLDSA44Ed25519:
		return nil
	case ssh.KeyAlgoRSA:
		ck, ok := pub.(ssh.CryptoPublicKey)
		if !ok {
			// ssh-agent keys only carry the wire form.
			if p, err := ssh.ParsePublicKey(pub.Marshal()); err == nil {
				ck, ok = p.(ssh.CryptoPublicKey)
			}
		}
		if !ok {
			return errors.New("unreadable RSA key")
		}
		rk, ok := ck.CryptoPublicKey().(*rsa.PublicKey)
		if !ok || rk.N.BitLen() < minRSABits {
			return fmt.Errorf("RSA keys must have at least %d bits", minRSABits)
		}
		return nil
	case ssh.KeyAlgoDSA:
		return errors.New("DSA keys are not accepted; use an Ed25519 key")
	}
	if _, ok := pub.(*ssh.Certificate); ok || strings.Contains(pub.Type(), "-cert-") || strings.HasSuffix(pub.Type(), "-cert") {
		return errors.New("SSH certificates are not accepted; paste the plain public key")
	}
	return fmt.Errorf("%s keys are not accepted; use an Ed25519 key", pub.Type())
}

// KindLabel is a short human name for a key type.
func KindLabel(t string) string {
	switch t {
	case ssh.KeyAlgoED25519:
		return "Ed25519"
	case ssh.KeyAlgoSKED25519:
		return "Ed25519 security key"
	case ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521:
		return "ECDSA"
	case ssh.KeyAlgoSKECDSA256:
		return "ECDSA security key"
	case ssh.KeyAlgoRSA:
		return "RSA"
	case ssh.KeyAlgoMLDSA44, ssh.KeyAlgoMLDSA65, ssh.KeyAlgoMLDSA87:
		return "ML-DSA"
	case KeyAlgoMLDSA44Ed25519:
		return "ML-DSA and Ed25519"
	}
	return t
}
