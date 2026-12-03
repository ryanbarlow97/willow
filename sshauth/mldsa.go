package sshauth

import (
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"strings"

	"golang.org/x/crypto/ssh"
)

// KeyAlgoMLDSA44Ed25519 is OpenSSH's post-quantum key type (OpenSSH 10.6,
// `ssh-keygen -t mldsa44-ed25519`): an ML-DSA-44 key and an Ed25519 key
// side by side. A signature holds one from each, and is good only when both
// are. golang.org/x/crypto/ssh does not know the type yet, so its public
// keys and signatures are read here, as OpenSSH's ssh-mldsa-eddsa.c writes
// them (draft-miller-sshm-mldsa44-ed25519-composite-sigs-00).
const KeyAlgoMLDSA44Ed25519 = "ssh-mldsa44-ed25519"

// What both halves sign is hybridPrefix, hybridLabel, a zero byte (SSH
// gives no context) and the SHA-512 of the message; hybridLabel is also the
// ML-DSA context.
const (
	hybridPrefix = "CompositeAlgorithmSignatures2025"
	hybridLabel  = "COMPSIG-MLDSA44-Ed25519-SHA512"
)

type hybridKey struct {
	mldsa *mldsa.PublicKey
	ed    ed25519.PublicKey
}

// parseHybridLine parses an authorized_keys line of this key type, which
// ssh.ParseAuthorizedKey refuses. Options before the key type are not read.
func parseHybridLine(line string) (ssh.PublicKey, string, error) {
	f := strings.Fields(line)
	if len(f) < 2 || f[0] != KeyAlgoMLDSA44Ed25519 {
		return nil, "", errors.New("not an " + KeyAlgoMLDSA44Ed25519 + " key")
	}
	blob, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil {
		return nil, "", err
	}
	var w struct {
		Name string
		Key  []byte
	}
	if err := ssh.Unmarshal(blob, &w); err != nil {
		return nil, "", err
	}
	if w.Name != KeyAlgoMLDSA44Ed25519 || len(w.Key) != mldsa.MLDSA44PublicKeySize+ed25519.PublicKeySize {
		return nil, "", errors.New("malformed " + KeyAlgoMLDSA44Ed25519 + " key")
	}
	mk, err := mldsa.NewPublicKey(mldsa.MLDSA44(), w.Key[:mldsa.MLDSA44PublicKeySize])
	if err != nil {
		return nil, "", err
	}
	return &hybridKey{mk, ed25519.PublicKey(w.Key[mldsa.MLDSA44PublicKeySize:])}, strings.Join(f[2:], " "), nil
}

func (k *hybridKey) Type() string { return KeyAlgoMLDSA44Ed25519 }

func (k *hybridKey) Marshal() []byte {
	return ssh.Marshal(struct {
		Name string
		Key  []byte
	}{KeyAlgoMLDSA44Ed25519, append(k.mldsa.Bytes(), k.ed...)})
}

func (k *hybridKey) Verify(data []byte, sig *ssh.Signature) error {
	if sig.Format != KeyAlgoMLDSA44Ed25519 || len(sig.Blob) != mldsa.MLDSA44SignatureSize+ed25519.SignatureSize || len(sig.Rest) != 0 {
		return errors.New("not an " + KeyAlgoMLDSA44Ed25519 + " signature")
	}
	h := sha512.Sum512(data)
	m := append([]byte(hybridPrefix+hybridLabel+"\x00"), h[:]...)
	mldsaSig, edSig := sig.Blob[:mldsa.MLDSA44SignatureSize], sig.Blob[mldsa.MLDSA44SignatureSize:]
	if mldsa.Verify(k.mldsa, m, mldsaSig, &mldsa.Options{Context: hybridLabel}) != nil || !ed25519.Verify(k.ed, m, edSig) {
		return errors.New("signature did not verify")
	}
	return nil
}
