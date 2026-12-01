// Package webauthntest is a software security key for tests: it answers
// Grove's WebAuthn options as a browser and authenticator would, with
// attestation "none".
package webauthntest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math/big"
	"sort"
)

// Key is a software authenticator holding one credential.
type Key struct {
	Alg       int // COSE algorithm: -7 (ES256), -8 (EdDSA) or -257 (RS256)
	ID        []byte
	SignCount uint32 // incremented before each signature; stays 0 if NoCounter
	NoCounter bool
	Flags     byte // authenticator data flags; 0 means user present (0x01)
	priv      crypto.Signer
}

// New makes a key using COSE algorithm alg.
func New(alg int) *Key {
	k := &Key{Alg: alg, ID: make([]byte, 32)}
	rand.Read(k.ID)
	var err error
	switch alg {
	case -7:
		k.priv, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case -8:
		_, k.priv, err = ed25519.GenerateKey(rand.Reader)
	case -257:
		k.priv, err = rsa.GenerateKey(rand.Reader, 2048)
	default:
		panic("webauthntest: unsupported algorithm")
	}
	if err != nil {
		panic(err)
	}
	return k
}

var b64u = base64.RawURLEncoding

// ---------------------------------------------------------------- CBOR encoding

// CBOR encodes v: int, int64, []byte, string, []any and map[any]any (int or
// string keys, written in canonical order), bool and nil.
func CBOR(v any) []byte {
	head := func(major byte, n uint64) []byte {
		switch {
		case n < 24:
			return []byte{major<<5 | byte(n)}
		case n < 1<<8:
			return []byte{major<<5 | 24, byte(n)}
		case n < 1<<16:
			return binary.BigEndian.AppendUint16([]byte{major<<5 | 25}, uint16(n))
		case n < 1<<32:
			return binary.BigEndian.AppendUint32([]byte{major<<5 | 26}, uint32(n))
		}
		return binary.BigEndian.AppendUint64([]byte{major<<5 | 27}, n)
	}
	switch x := v.(type) {
	case int:
		return CBOR(int64(x))
	case int64:
		if x >= 0 {
			return head(0, uint64(x))
		}
		return head(1, uint64(-1-x))
	case []byte:
		return append(head(2, uint64(len(x))), x...)
	case string:
		return append(head(3, uint64(len(x))), x...)
	case []any:
		out := head(4, uint64(len(x)))
		for _, e := range x {
			out = append(out, CBOR(e)...)
		}
		return out
	case map[any]any:
		keys := make([][]byte, 0, len(x))
		enc := map[string][]byte{}
		for k, e := range x {
			kb := CBOR(k)
			keys = append(keys, kb)
			enc[string(kb)] = CBOR(e)
		}
		sort.Slice(keys, func(i, j int) bool {
			if len(keys[i]) != len(keys[j]) {
				return len(keys[i]) < len(keys[j])
			}
			return string(keys[i]) < string(keys[j])
		})
		out := head(5, uint64(len(x)))
		for _, kb := range keys {
			out = append(append(out, kb...), enc[string(kb)]...)
		}
		return out
	case bool:
		if x {
			return []byte{0xf5}
		}
		return []byte{0xf4}
	case nil:
		return []byte{0xf6}
	}
	panic("webauthntest: cannot encode value")
}

// COSEKey is the credential's public key as a COSE_Key.
func (k *Key) COSEKey() []byte {
	switch p := k.priv.Public().(type) {
	case *ecdsa.PublicKey:
		b, _ := p.Bytes()
		return CBOR(map[any]any{1: 2, 3: -7, -1: 1, -2: b[1:33], -3: b[33:65]})
	case ed25519.PublicKey:
		return CBOR(map[any]any{1: 1, 3: -8, -1: 6, -2: []byte(p)})
	case *rsa.PublicKey:
		return CBOR(map[any]any{1: 3, 3: -257, -1: p.N.Bytes(), -2: big.NewInt(int64(p.E)).Bytes()})
	}
	panic("webauthntest: unknown key")
}

// ---------------------------------------------------------------- ceremonies

// Options are the parts of Grove's options a key reads.
type Options struct {
	Challenge string `json:"challenge"`
	RPID      string `json:"rpId"`
	RP        struct {
		ID string `json:"id"`
	} `json:"rp"`
	User struct {
		ID string `json:"id"`
	} `json:"user"`
	AllowCredentials []struct {
		ID string `json:"id"`
	} `json:"allowCredentials"`
}

// ParseOptions reads Grove's options JSON.
func ParseOptions(js string) Options {
	var o Options
	if err := json.Unmarshal([]byte(js), &o); err != nil {
		panic(err)
	}
	return o
}

// ClientData is the browser's client data JSON for a ceremony.
func ClientData(typ, challenge, origin string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": origin, "crossOrigin": false})
	return b
}

func (k *Key) authData(rpID string, attested []byte) []byte {
	h := sha256.Sum256([]byte(rpID))
	flags := k.Flags
	if flags == 0 {
		flags = 0x01
	}
	if attested != nil {
		flags |= 0x40
	}
	if !k.NoCounter {
		k.SignCount++
	}
	out := append(h[:], flags)
	out = binary.BigEndian.AppendUint32(out, k.SignCount)
	return append(out, attested...)
}

// Create answers registration options from origin as the JSON Grove's
// script posts.
func (k *Key) Create(optionsJSON, origin string) string {
	o := ParseOptions(optionsJSON)
	return k.CreateWith(o.RP.ID, ClientData("webauthn.create", o.Challenge, origin))
}

// CreateWith registers for rpID with the given client data.
func (k *Key) CreateWith(rpID string, clientData []byte) string {
	att := make([]byte, 16) // AAGUID: zero, as with attestation "none"
	att = binary.BigEndian.AppendUint16(att, uint16(len(k.ID)))
	att = append(append(att, k.ID...), k.COSEKey()...)
	ao := CBOR(map[any]any{"fmt": "none", "attStmt": map[any]any{}, "authData": k.authData(rpID, att)})
	b, _ := json.Marshal(map[string]string{"id": b64u.EncodeToString(k.ID), "clientDataJSON": b64u.EncodeToString(clientData),
		"attestationObject": b64u.EncodeToString(ao)})
	return string(b)
}

// Get answers sign-in options from origin as the JSON Grove's script posts.
func (k *Key) Get(optionsJSON, origin string) string {
	o := ParseOptions(optionsJSON)
	return k.GetWith(o.RPID, ClientData("webauthn.get", o.Challenge, origin))
}

// GetWith signs for rpID with the given client data.
func (k *Key) GetWith(rpID string, clientData []byte) string {
	ad := k.authData(rpID, nil)
	h := sha256.Sum256(clientData)
	msg := append(append([]byte(nil), ad...), h[:]...)
	var sig []byte
	var err error
	switch p := k.priv.(type) {
	case ed25519.PrivateKey:
		sig = ed25519.Sign(p, msg)
	default:
		d := sha256.Sum256(msg)
		sig, err = k.priv.Sign(rand.Reader, d[:], crypto.SHA256)
	}
	if err != nil {
		panic(err)
	}
	b, _ := json.Marshal(map[string]string{"id": b64u.EncodeToString(k.ID), "clientDataJSON": b64u.EncodeToString(clientData),
		"authenticatorData": b64u.EncodeToString(ad), "signature": b64u.EncodeToString(sig)})
	return string(b)
}
