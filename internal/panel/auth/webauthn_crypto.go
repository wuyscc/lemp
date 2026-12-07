package auth

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/asn1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
)

const (
	coseAlgES256 = -7
	coseAlgEdDSA = -8

	coseKtyOKP = 1
	coseKtyEC2 = 2

	coseCrvP256    = 1
	coseCrvEd25519 = 6
)

func b64urlEncode(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

func b64urlDecode(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

type regCredentialPayload struct {
	ID       string `json:"id"`
	RawID    string `json:"rawId"`
	Type     string `json:"type"`
	Response struct {
		ClientDataJSON    string   `json:"clientDataJSON"`
		AttestationObject string   `json:"attestationObject"`
		Transports        []string `json:"transports"`
	} `json:"response"`
}

type authAssertionPayload struct {
	ID       string `json:"id"`
	RawID    string `json:"rawId"`
	Type     string `json:"type"`
	Response struct {
		ClientDataJSON    string `json:"clientDataJSON"`
		AuthenticatorData string `json:"authenticatorData"`
		Signature         string `json:"signature"`
	} `json:"response"`
}

type collectedClientData struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	Origin    string `json:"origin"`
}

type verifiedRegistration struct {
	CredentialID []byte
	PublicKey    []byte
	Alg          int
	SignCount    uint32
	Transports   []string
}

type parsedAssertion struct {
	CredentialID []byte
	payload      authAssertionPayload
}

func verifyClientData(rawB64, wantType string, wantChallenge []byte, wantOrigin string) ([]byte, error) {
	raw, err := b64urlDecode(rawB64)
	if err != nil {
		return nil, ErrInvalidWebAuthn
	}
	var cd collectedClientData
	if err := json.Unmarshal(raw, &cd); err != nil {
		return nil, ErrInvalidWebAuthn
	}
	if cd.Type != wantType || cd.Origin != wantOrigin {
		return nil, ErrInvalidWebAuthn
	}
	gotChallenge, err := b64urlDecode(cd.Challenge)
	if err != nil || subtle.ConstantTimeCompare(gotChallenge, wantChallenge) != 1 {
		return nil, ErrInvalidWebAuthn
	}
	return raw, nil
}

// verifyPasskeyRegistration validates a WebAuthn registration response (clientDataJSON,
// attestationObject, RP ID hash, flags, and COSE public key) without touching storage.
func verifyPasskeyRegistration(challenge []byte, rpID, origin string, credJSON []byte) (verifiedRegistration, error) {
	var cred regCredentialPayload
	if err := json.Unmarshal(credJSON, &cred); err != nil {
		return verifiedRegistration{}, ErrInvalidWebAuthn
	}
	if cred.Type != "" && cred.Type != "public-key" {
		return verifiedRegistration{}, ErrInvalidWebAuthn
	}
	if _, err := verifyClientData(cred.Response.ClientDataJSON, "webauthn.create", challenge, origin); err != nil {
		return verifiedRegistration{}, err
	}
	attBytes, err := b64urlDecode(cred.Response.AttestationObject)
	if err != nil {
		return verifiedRegistration{}, ErrInvalidWebAuthn
	}
	attObj, rest, err := cborDecode(attBytes)
	if err != nil || len(rest) != 0 {
		return verifiedRegistration{}, ErrInvalidWebAuthn
	}
	attMap, ok := attObj.(map[any]any)
	if !ok {
		return verifiedRegistration{}, ErrInvalidWebAuthn
	}
	authData, ok := attMap["authData"].([]byte)
	if !ok || len(authData) < 55 {
		return verifiedRegistration{}, ErrInvalidWebAuthn
	}
	rpHash := sha256.Sum256([]byte(rpID))
	if !bytes.Equal(authData[:32], rpHash[:]) {
		return verifiedRegistration{}, ErrInvalidWebAuthn
	}
	flags := authData[32]
	if flags&0x01 == 0 || flags&0x40 == 0 {
		return verifiedRegistration{}, ErrInvalidWebAuthn
	}
	signCount := binary.BigEndian.Uint32(authData[33:37])
	credIDLen := int(binary.BigEndian.Uint16(authData[53:55]))
	if credIDLen == 0 || len(authData) < 55+credIDLen {
		return verifiedRegistration{}, ErrInvalidWebAuthn
	}
	credID := authData[55 : 55+credIDLen]
	coseObj, _, err := cborDecode(authData[55+credIDLen:])
	if err != nil {
		return verifiedRegistration{}, ErrInvalidWebAuthn
	}
	alg, pubKey, err := extractCOSEPublicKey(coseObj)
	if err != nil {
		return verifiedRegistration{}, ErrInvalidWebAuthn
	}
	return verifiedRegistration{
		CredentialID: credID,
		PublicKey:    pubKey,
		Alg:          alg,
		SignCount:    signCount,
		Transports:   cred.Response.Transports,
	}, nil
}

// parsePasskeyAssertion decodes the assertion JSON and extracts the credential ID
// needed to look up the stored public key.
func parsePasskeyAssertion(assertionJSON []byte) (parsedAssertion, error) {
	var assertion authAssertionPayload
	if err := json.Unmarshal(assertionJSON, &assertion); err != nil {
		return parsedAssertion{}, ErrInvalidWebAuthn
	}
	if assertion.Type != "" && assertion.Type != "public-key" {
		return parsedAssertion{}, ErrInvalidWebAuthn
	}
	rawID := assertion.RawID
	if rawID == "" {
		rawID = assertion.ID
	}
	credID, err := b64urlDecode(rawID)
	if err != nil || len(credID) == 0 {
		return parsedAssertion{}, ErrInvalidWebAuthn
	}
	return parsedAssertion{CredentialID: credID, payload: assertion}, nil
}

// verifyPasskeyAssertion verifies clientDataJSON, authenticatorData, signCount monotonicity,
// and the cryptographic signature against the stored public key, returning the updated signCount.
func verifyPasskeyAssertion(a parsedAssertion, challenge []byte, rpID, origin string, pubKey []byte, alg int, storedCount uint32) (uint32, error) {
	clientDataBytes, err := verifyClientData(a.payload.Response.ClientDataJSON, "webauthn.get", challenge, origin)
	if err != nil {
		return 0, ErrInvalidWebAuthn
	}
	authDataBytes, err := b64urlDecode(a.payload.Response.AuthenticatorData)
	if err != nil || len(authDataBytes) < 37 {
		return 0, ErrInvalidWebAuthn
	}
	rpHash := sha256.Sum256([]byte(rpID))
	if !bytes.Equal(authDataBytes[:32], rpHash[:]) {
		return 0, ErrInvalidWebAuthn
	}
	if authDataBytes[32]&0x01 == 0 {
		return 0, ErrInvalidWebAuthn
	}
	newCount := binary.BigEndian.Uint32(authDataBytes[33:37])
	if (storedCount > 0 || newCount > 0) && newCount <= storedCount {
		return 0, ErrInvalidWebAuthn
	}
	sigBytes, err := b64urlDecode(a.payload.Response.Signature)
	if err != nil || len(sigBytes) == 0 {
		return 0, ErrInvalidWebAuthn
	}

	clientDataHash := sha256.Sum256(clientDataBytes)
	signedData := make([]byte, len(authDataBytes)+len(clientDataHash))
	copy(signedData, authDataBytes)
	copy(signedData[len(authDataBytes):], clientDataHash[:])

	if !verifyWebAuthnSignature(alg, pubKey, signedData, sigBytes) {
		return 0, ErrInvalidWebAuthn
	}
	return newCount, nil
}

func verifyWebAuthnSignature(alg int, pubKey, signedData, sig []byte) bool {
	switch alg {
	case coseAlgES256:
		if len(pubKey) != 65 || pubKey[0] != 0x04 {
			return false
		}
		var ecdsaSig struct {
			R, S *big.Int
		}
		rest, err := asn1.Unmarshal(sig, &ecdsaSig)
		if err != nil || len(rest) != 0 || ecdsaSig.R == nil || ecdsaSig.S == nil {
			return false
		}
		pub := &ecdsa.PublicKey{
			Curve: elliptic.P256(),
			X:     new(big.Int).SetBytes(pubKey[1:33]),
			Y:     new(big.Int).SetBytes(pubKey[33:65]),
		}
		digest := sha256.Sum256(signedData)
		return ecdsa.Verify(pub, digest[:], ecdsaSig.R, ecdsaSig.S)
	case coseAlgEdDSA:
		if len(pubKey) != ed25519.PublicKeySize {
			return false
		}
		return ed25519.Verify(ed25519.PublicKey(pubKey), signedData, sig)
	default:
		return false
	}
}

func extractCOSEPublicKey(obj any) (int, []byte, error) {
	m, ok := obj.(map[any]any)
	if !ok {
		return 0, nil, errors.New("cose key is not a map")
	}
	kty, ok := coseInt(m[int64(1)])
	if !ok {
		return 0, nil, errors.New("missing kty")
	}
	alg, ok := coseInt(m[int64(3)])
	if !ok {
		return 0, nil, errors.New("missing alg")
	}
	crv, ok := coseInt(m[int64(-1)])
	if !ok {
		return 0, nil, errors.New("missing crv")
	}
	switch kty {
	case coseKtyEC2:
		if alg != coseAlgES256 || crv != coseCrvP256 {
			return 0, nil, fmt.Errorf("unsupported EC2 alg=%d crv=%d", alg, crv)
		}
		x, okX := m[int64(-2)].([]byte)
		y, okY := m[int64(-3)].([]byte)
		if !okX || !okY || len(x) != 32 || len(y) != 32 {
			return 0, nil, errors.New("invalid P-256 coordinates")
		}
		uncompressed := make([]byte, 65)
		uncompressed[0] = 0x04
		copy(uncompressed[1:33], x)
		copy(uncompressed[33:65], y)
		if _, err := ecdh.P256().NewPublicKey(uncompressed); err != nil {
			return 0, nil, errors.New("point not on P-256")
		}
		return coseAlgES256, uncompressed, nil
	case coseKtyOKP:
		if alg != coseAlgEdDSA || crv != coseCrvEd25519 {
			return 0, nil, fmt.Errorf("unsupported OKP alg=%d crv=%d", alg, crv)
		}
		x, okX := m[int64(-2)].([]byte)
		if !okX || len(x) != ed25519.PublicKeySize {
			return 0, nil, errors.New("invalid Ed25519 public key")
		}
		out := make([]byte, len(x))
		copy(out, x)
		return coseAlgEdDSA, out, nil
	default:
		return 0, nil, fmt.Errorf("unsupported kty=%d", kty)
	}
}

func coseInt(v any) (int64, bool) {
	n, ok := v.(int64)
	return n, ok
}

// ---- minimal CBOR decoder (RFC 8949) ----

type cborReader struct {
	b   []byte
	pos int
}

func cborDecode(data []byte) (any, []byte, error) {
	r := &cborReader{b: data}
	v, err := r.readItem(0)
	if err != nil {
		return nil, nil, err
	}
	return v, data[r.pos:], nil
}

func (r *cborReader) readByte() (byte, error) {
	if r.pos >= len(r.b) {
		return 0, errors.New("cbor: unexpected EOF")
	}
	v := r.b[r.pos]
	r.pos++
	return v, nil
}

func (r *cborReader) readBytes(n int) ([]byte, error) {
	if n < 0 || r.pos+n > len(r.b) {
		return nil, errors.New("cbor: unexpected EOF")
	}
	out := r.b[r.pos : r.pos+n]
	r.pos += n
	return out, nil
}

func (r *cborReader) readUint(ai byte) (uint64, error) {
	switch {
	case ai < 24:
		return uint64(ai), nil
	case ai == 24:
		v, err := r.readByte()
		return uint64(v), err
	case ai == 25:
		b, err := r.readBytes(2)
		if err != nil {
			return 0, err
		}
		return uint64(binary.BigEndian.Uint16(b)), nil
	case ai == 26:
		b, err := r.readBytes(4)
		if err != nil {
			return 0, err
		}
		return uint64(binary.BigEndian.Uint32(b)), nil
	case ai == 27:
		b, err := r.readBytes(8)
		if err != nil {
			return 0, err
		}
		return binary.BigEndian.Uint64(b), nil
	default:
		return 0, errors.New("cbor: unsupported additional info")
	}
}

func (r *cborReader) readItem(depth int) (any, error) {
	if depth > 16 {
		return nil, errors.New("cbor: max depth exceeded")
	}
	ib, err := r.readByte()
	if err != nil {
		return nil, err
	}
	major := ib >> 5
	ai := ib & 0x1f

	switch major {
	case 0: // unsigned int
		n, err := r.readUint(ai)
		if err != nil || n > math.MaxInt64 {
			return nil, errors.New("cbor: uint overflow")
		}
		return int64(n), nil
	case 1: // negative int (-1 - n)
		n, err := r.readUint(ai)
		if err != nil || n > math.MaxInt64 {
			return nil, errors.New("cbor: nint overflow")
		}
		return -1 - int64(n), nil
	case 2: // byte string
		n, err := r.readUint(ai)
		if err != nil || n > uint64(len(r.b)-r.pos) {
			return nil, errors.New("cbor: invalid byte string length")
		}
		raw, err := r.readBytes(int(n))
		if err != nil {
			return nil, err
		}
		cp := make([]byte, len(raw))
		copy(cp, raw)
		return cp, nil
	case 3: // text string
		n, err := r.readUint(ai)
		if err != nil || n > uint64(len(r.b)-r.pos) {
			return nil, errors.New("cbor: invalid text string length")
		}
		raw, err := r.readBytes(int(n))
		if err != nil {
			return nil, err
		}
		return string(raw), nil
	case 4: // array
		n, err := r.readUint(ai)
		if err != nil || n > uint64(len(r.b)-r.pos) {
			return nil, errors.New("cbor: invalid array length")
		}
		out := make([]any, 0, int(n))
		for range int(n) {
			v, err := r.readItem(depth + 1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case 5: // map
		n, err := r.readUint(ai)
		if err != nil || n > uint64(len(r.b)-r.pos) {
			return nil, errors.New("cbor: invalid map length")
		}
		out := make(map[any]any, int(n))
		for range int(n) {
			k, err := r.readItem(depth + 1)
			if err != nil {
				return nil, err
			}
			v, err := r.readItem(depth + 1)
			if err != nil {
				return nil, err
			}
			out[k] = v
		}
		return out, nil
	case 6: // tag
		if _, err := r.readUint(ai); err != nil {
			return nil, err
		}
		return r.readItem(depth + 1)
	case 7: // simple / float
		switch ai {
		case 20:
			return false, nil
		case 21:
			return true, nil
		case 22, 23:
			return nil, nil
		case 24:
			v, err := r.readByte()
			return v, err
		case 25:
			_, err := r.readBytes(2)
			return nil, err
		case 26:
			_, err := r.readBytes(4)
			return nil, err
		case 27:
			_, err := r.readBytes(8)
			return nil, err
		default:
			return nil, errors.New("cbor: unsupported simple value")
		}
	default:
		return nil, errors.New("cbor: invalid major type")
	}
}
