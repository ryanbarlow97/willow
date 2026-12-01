package store

// The relying-party half of WebAuthn (W3C Web Authentication, Level 2) that
// Grove needs for security keys and passkeys as a second factor: checking a
// new credential (registration) and a signature from it (assertion). Grove
// asks for attestation "none", so it trusts the key the browser reports
// without checking who made the authenticator; it parses only the CBOR,
// COSE keys and authenticator data that this needs, and verifies ES256,
// EdDSA (Ed25519) and RS256 signatures with the standard library.

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
)

// COSE algorithm identifiers Grove accepts (IANA COSE Algorithms registry).
const (
	coseES256 = -7
	coseEdDSA = -8
	coseRS256 = -257
)

// Authenticator data flags.
const (
	flagUP = 0x01 // user present
	flagAT = 0x40 // attested credential data included
	flagED = 0x80 // extension data included
)

var errCBOR = errors.New("malformed CBOR")

// ---------------------------------------------------------------- CBOR

// cborDecode reads one CBOR data item (RFC 8949) from b and returns it and
// the bytes after it. Only what WebAuthn uses is supported: integers, byte
// and text strings, arrays, maps and the simple values false, true and null,
// all of definite length. Integers are int64; maps are map[any]any keyed by
// int64 or string.
func cborDecode(b []byte) (any, []byte, error) { return cborItem(b, 0) }

func cborItem(b []byte, depth int) (any, []byte, error) {
	if depth > 16 || len(b) == 0 {
		return nil, nil, errCBOR
	}
	major, info := b[0]>>5, b[0]&0x1f
	b = b[1:]
	var n uint64
	switch {
	case info < 24:
		n = uint64(info)
	case info <= 27:
		size := 1 << (info - 24)
		if len(b) < size {
			return nil, nil, errCBOR
		}
		for _, c := range b[:size] {
			n = n<<8 | uint64(c)
		}
		b = b[size:]
	default: // indefinite lengths and reserved values
		return nil, nil, errCBOR
	}
	switch major {
	case 0:
		if n > math.MaxInt64 {
			return nil, nil, errCBOR
		}
		return int64(n), b, nil
	case 1:
		if n > math.MaxInt64 {
			return nil, nil, errCBOR
		}
		return -1 - int64(n), b, nil
	case 2, 3:
		if n > uint64(len(b)) {
			return nil, nil, errCBOR
		}
		s := b[:n]
		if major == 3 {
			return string(s), b[n:], nil
		}
		return append([]byte(nil), s...), b[n:], nil
	case 4:
		if n > uint64(len(b)) { // every item takes at least a byte
			return nil, nil, errCBOR
		}
		out := make([]any, 0, n)
		for range n {
			v, rest, err := cborItem(b, depth+1)
			if err != nil {
				return nil, nil, err
			}
			out, b = append(out, v), rest
		}
		return out, b, nil
	case 5:
		if n > uint64(len(b))/2 {
			return nil, nil, errCBOR
		}
		out := make(map[any]any, n)
		for range n {
			k, rest, err := cborItem(b, depth+1)
			if err != nil {
				return nil, nil, err
			}
			switch k.(type) {
			case int64, string:
			default:
				return nil, nil, errCBOR
			}
			if _, dup := out[k]; dup {
				return nil, nil, errCBOR
			}
			v, rest, err := cborItem(rest, depth+1)
			if err != nil {
				return nil, nil, err
			}
			out[k], b = v, rest
		}
		return out, b, nil
	case 6: // a tag: WebAuthn uses none, but skipping one is harmless
		return cborItem(b, depth+1)
	case 7:
		switch info {
		case 20:
			return false, b, nil
		case 21:
			return true, b, nil
		case 22:
			return nil, b, nil
		}
	}
	return nil, nil, errCBOR
}

// ---------------------------------------------------------------- COSE keys

// coseKey is a credential public key (RFC 9053), parsed.
type coseKey struct {
	pub crypto.PublicKey
}

func coseBytes(m map[any]any, label int64, size int) ([]byte, error) {
	v, ok := m[label].([]byte)
	if !ok || (size > 0 && len(v) != size) {
		return nil, fmt.Errorf("COSE key parameter %d is missing or the wrong size", label)
	}
	return v, nil
}

// parseCOSEKey reads a COSE_Key from the front of b and returns it and the
// bytes after it.
func parseCOSEKey(b []byte) (*coseKey, []byte, error) {
	v, rest, err := cborDecode(b)
	if err != nil {
		return nil, nil, err
	}
	m, ok := v.(map[any]any)
	if !ok {
		return nil, nil, errors.New("the credential public key is not a COSE key")
	}
	kty, _ := m[int64(1)].(int64)
	alg, _ := m[int64(3)].(int64)
	crv, _ := m[int64(-1)].(int64)
	k := &coseKey{}
	switch {
	case kty == 2 && alg == coseES256 && crv == 1: // EC2, P-256
		x, err := coseBytes(m, -2, 32)
		if err != nil {
			return nil, nil, err
		}
		y, err := coseBytes(m, -3, 32)
		if err != nil {
			return nil, nil, err
		}
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
		if err != nil {
			return nil, nil, fmt.Errorf("the credential public key is not a P-256 point: %w", err)
		}
		k.pub = pub
	case kty == 1 && alg == coseEdDSA && crv == 6: // OKP, Ed25519
		x, err := coseBytes(m, -2, ed25519.PublicKeySize)
		if err != nil {
			return nil, nil, err
		}
		k.pub = ed25519.PublicKey(x)
	case kty == 3 && alg == coseRS256:
		n, err := coseBytes(m, -1, 0)
		if err != nil {
			return nil, nil, err
		}
		e, err := coseBytes(m, -2, 0)
		if err != nil {
			return nil, nil, err
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n)}
		if len(e) == 0 || len(e) > 4 {
			return nil, nil, errors.New("the RSA public exponent is out of range")
		}
		for _, c := range e {
			pub.E = pub.E<<8 | int(c)
		}
		if pub.N.BitLen() < 2048 || pub.E < 3 || pub.E%2 == 0 {
			return nil, nil, errors.New("RSA credential keys must be at least 2048 bits with an odd exponent")
		}
		k.pub = pub
	default:
		return nil, nil, fmt.Errorf("unsupported credential key (type %d, algorithm %d); Grove accepts ES256, EdDSA and RS256", kty, alg)
	}
	return k, rest, nil
}

// verify checks sig over msg.
func (k *coseKey) verify(msg, sig []byte) bool {
	switch pub := k.pub.(type) {
	case *ecdsa.PublicKey:
		h := sha256.Sum256(msg)
		return ecdsa.VerifyASN1(pub, h[:], sig)
	case ed25519.PublicKey:
		return ed25519.Verify(pub, msg, sig)
	case *rsa.PublicKey:
		h := sha256.Sum256(msg)
		return rsa.VerifyPKCS1v15(pub, crypto.SHA256, h[:], sig) == nil
	}
	return false
}

// ---------------------------------------------------------------- ceremonies

// RelyingParty is the site credentials are bound to: Grove's origin as the
// browser sees it (such as https://grove.example.org) and its host name,
// the RP ID.
type RelyingParty struct {
	ID     string
	Origin string
}

var b64u = base64.RawURLEncoding

// unb64u decodes base64url, with or without padding.
func unb64u(s string) ([]byte, error) { return b64u.DecodeString(strings.TrimRight(s, "=")) }

// authData is the authenticator data of a registration or an assertion.
type authData struct {
	flags     byte
	signCount uint32
	credID    []byte // registration only
	keyBytes  []byte
}

func parseAuthData(b []byte, rp RelyingParty, registering bool) (*authData, error) {
	if len(b) < 37 {
		return nil, errors.New("the authenticator data is too short")
	}
	want := sha256.Sum256([]byte(rp.ID))
	if subtle.ConstantTimeCompare(b[:32], want[:]) != 1 {
		return nil, fmt.Errorf("the security key answered for another site, not %s", rp.ID)
	}
	ad := &authData{flags: b[32], signCount: binary.BigEndian.Uint32(b[33:37])}
	if ad.flags&flagUP == 0 {
		return nil, errors.New("the security key did not confirm that someone touched it")
	}
	rest := b[37:]
	if registering {
		if ad.flags&flagAT == 0 || len(rest) < 18 {
			return nil, errors.New("the security key sent no credential")
		}
		n := int(binary.BigEndian.Uint16(rest[16:18])) // after the 16-byte AAGUID
		rest = rest[18:]
		if n == 0 || n > 1023 || len(rest) < n {
			return nil, errors.New("the credential ID is malformed")
		}
		ad.credID, rest = append([]byte(nil), rest[:n]...), rest[n:]
		_, after, err := parseCOSEKey(rest) // a key Grove can use
		if err != nil {
			return nil, err
		}
		ad.keyBytes, rest = append([]byte(nil), rest[:len(rest)-len(after)]...), after
	} else if ad.flags&flagAT != 0 {
		return nil, errors.New("unexpected credential data in a signature")
	}
	if ad.flags&flagED != 0 {
		if _, after, err := cborDecode(rest); err != nil {
			return nil, err
		} else {
			rest = after
		}
	}
	if len(rest) != 0 {
		return nil, errors.New("trailing bytes after the authenticator data")
	}
	return ad, nil
}

// checkClientData checks the browser's record of a ceremony: its type, that
// it signs this challenge, and that it ran on Grove's own origin.
func checkClientData(raw []byte, typ string, challenge []byte, rp RelyingParty) error {
	var cd struct {
		Type        string `json:"type"`
		Challenge   string `json:"challenge"`
		Origin      string `json:"origin"`
		CrossOrigin bool   `json:"crossOrigin"`
	}
	if err := json.Unmarshal(raw, &cd); err != nil {
		return errors.New("the browser's client data is not JSON")
	}
	if cd.Type != typ {
		return fmt.Errorf("the browser answered %q, not %q", cd.Type, typ)
	}
	got, err := unb64u(cd.Challenge)
	if err != nil || len(challenge) == 0 || subtle.ConstantTimeCompare(got, challenge) != 1 {
		return errors.New("the security key signed a different or expired request")
	}
	if cd.Origin != rp.Origin || cd.CrossOrigin {
		return fmt.Errorf("the request came from %s, not %s", cd.Origin, rp.Origin)
	}
	return nil
}

// newCredential is a credential the browser created, checked.
type newCredential struct {
	id        []byte
	publicKey []byte // the COSE key as the authenticator sent it
	signCount uint32
}

// verifyRegistration checks the JSON the browser sends after
// navigator.credentials.create: base64url clientDataJSON and
// attestationObject. The attestation statement is not checked (Grove asks
// for attestation "none").
func verifyRegistration(credential string, challenge []byte, rp RelyingParty) (*newCredential, error) {
	var in struct {
		ID                string `json:"id"`
		ClientDataJSON    string `json:"clientDataJSON"`
		AttestationObject string `json:"attestationObject"`
	}
	if err := json.Unmarshal([]byte(credential), &in); err != nil {
		return nil, errors.New("the browser sent no security key")
	}
	cdj, err := unb64u(in.ClientDataJSON)
	if err != nil {
		return nil, errors.New("the client data is not base64url")
	}
	if err := checkClientData(cdj, "webauthn.create", challenge, rp); err != nil {
		return nil, err
	}
	ao, err := unb64u(in.AttestationObject)
	if err != nil {
		return nil, errors.New("the attestation object is not base64url")
	}
	v, rest, err := cborDecode(ao)
	if err != nil || len(rest) != 0 {
		return nil, errors.New("the attestation object is malformed")
	}
	m, _ := v.(map[any]any)
	raw, ok := m["authData"].([]byte)
	if _, isStr := m["fmt"].(string); !ok || !isStr {
		return nil, errors.New("the attestation object has no authenticator data")
	}
	ad, err := parseAuthData(raw, rp, true)
	if err != nil {
		return nil, err
	}
	if id, err := unb64u(in.ID); err != nil || subtle.ConstantTimeCompare(id, ad.credID) != 1 {
		return nil, errors.New("the credential ID does not match the authenticator data")
	}
	return &newCredential{id: ad.credID, publicKey: ad.keyBytes, signCount: ad.signCount}, nil
}

// assertion is the JSON the browser sends after navigator.credentials.get.
type assertion struct {
	ID                string `json:"id"`
	ClientDataJSON    string `json:"clientDataJSON"`
	AuthenticatorData string `json:"authenticatorData"`
	Signature         string `json:"signature"`
}

func parseAssertion(s string) (*assertion, []byte, error) {
	var a assertion
	if err := json.Unmarshal([]byte(s), &a); err != nil {
		return nil, nil, errors.New("the browser sent no security key signature")
	}
	id, err := unb64u(a.ID)
	if err != nil || len(id) == 0 {
		return nil, nil, errors.New("the credential ID is not base64url")
	}
	return &a, id, nil
}

// verifyAssertion checks a signature by the credential with COSE key
// publicKey, and returns the authenticator's new signature counter.
func (a *assertion) verify(publicKey []byte, challenge []byte, rp RelyingParty) (uint32, error) {
	cdj, err := unb64u(a.ClientDataJSON)
	if err != nil {
		return 0, errors.New("the client data is not base64url")
	}
	if err := checkClientData(cdj, "webauthn.get", challenge, rp); err != nil {
		return 0, err
	}
	raw, err := unb64u(a.AuthenticatorData)
	if err != nil {
		return 0, errors.New("the authenticator data is not base64url")
	}
	ad, err := parseAuthData(raw, rp, false)
	if err != nil {
		return 0, err
	}
	sig, err := unb64u(a.Signature)
	if err != nil {
		return 0, errors.New("the signature is not base64url")
	}
	key, rest, err := parseCOSEKey(publicKey)
	if err != nil || len(rest) != 0 {
		return 0, errors.New("the stored credential key is unreadable")
	}
	h := sha256.Sum256(cdj)
	if !key.verify(append(append([]byte(nil), raw...), h[:]...), sig) {
		return 0, errors.New("the signature does not verify")
	}
	return ad.signCount, nil
}
