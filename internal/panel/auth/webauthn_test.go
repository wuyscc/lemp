package auth

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math/big"
	"testing"
	"time"
)

// minimal CBOR encoder for constructing test attestationObjects and COSE keys.
func cborUint(major byte, n uint64) []byte {
	major <<= 5
	switch {
	case n < 24:
		return []byte{major | byte(n)}
	case n <= 0xff:
		return []byte{major | 24, byte(n)}
	case n <= 0xffff:
		b := []byte{major | 25, 0, 0}
		binary.BigEndian.PutUint16(b[1:], uint16(n))
		return b
	case n <= 0xffffffff:
		b := make([]byte, 5)
		b[0] = major | 26
		binary.BigEndian.PutUint32(b[1:], uint32(n))
		return b
	default:
		b := make([]byte, 9)
		b[0] = major | 27
		binary.BigEndian.PutUint64(b[1:], n)
		return b
	}
}

func cborInt(v int64) []byte {
	if v >= 0 {
		return cborUint(0, uint64(v))
	}
	return cborUint(1, uint64(-1-v))
}

func cborBytes(b []byte) []byte {
	out := cborUint(2, uint64(len(b)))
	return append(out, b...)
}

func cborText(s string) []byte {
	out := cborUint(3, uint64(len(s)))
	return append(out, s...)
}

func cborMap(pairs ...[2][]byte) []byte {
	out := cborUint(5, uint64(len(pairs)))
	for _, p := range pairs {
		out = append(out, p[0]...)
		out = append(out, p[1]...)
	}
	return out
}

func pad32(b []byte) []byte {
	if len(b) == 32 {
		return b
	}
	out := make([]byte, 32)
	copy(out[32-len(b):], b)
	return out
}

func buildAttestationCredential(t *testing.T, challengeB64, origin, rpID string, credID, coseKey []byte, transports []string) []byte {
	t.Helper()
	cdJSON, _ := json.Marshal(map[string]any{
		"type":      "webauthn.create",
		"challenge": challengeB64,
		"origin":    origin,
	})
	rpHash := sha256.Sum256([]byte(rpID))
	var authData []byte
	authData = append(authData, rpHash[:]...)
	authData = append(authData, 0x41) // UP (0x01) | AT (0x40)
	var sc [4]byte
	authData = append(authData, sc[:]...)
	authData = append(authData, make([]byte, 16)...) // aaguid
	var cidLen [2]byte
	binary.BigEndian.PutUint16(cidLen[:], uint16(len(credID)))
	authData = append(authData, cidLen[:]...)
	authData = append(authData, credID...)
	authData = append(authData, coseKey...)

	attObj := cborMap(
		[2][]byte{cborText("fmt"), cborText("none")},
		[2][]byte{cborText("attStmt"), cborMap()},
		[2][]byte{cborText("authData"), cborBytes(authData)},
	)

	payload, _ := json.Marshal(map[string]any{
		"id":    b64urlEncode(credID),
		"rawId": b64urlEncode(credID),
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    b64urlEncode(cdJSON),
			"attestationObject": b64urlEncode(attObj),
			"transports":        transports,
		},
	})
	return payload
}

func buildAssertion(t *testing.T, challengeB64, origin, rpID string, credID []byte, signCount uint32, signFn func([]byte) []byte) []byte {
	t.Helper()
	cdJSON, _ := json.Marshal(map[string]any{
		"type":      "webauthn.get",
		"challenge": challengeB64,
		"origin":    origin,
	})
	rpHash := sha256.Sum256([]byte(rpID))
	var authData []byte
	authData = append(authData, rpHash[:]...)
	authData = append(authData, 0x01) // UP
	var sc [4]byte
	binary.BigEndian.PutUint32(sc[:], signCount)
	authData = append(authData, sc[:]...)

	cdHash := sha256.Sum256(cdJSON)
	signed := append(append([]byte{}, authData...), cdHash[:]...)
	sig := signFn(signed)

	payload, _ := json.Marshal(map[string]any{
		"id":    b64urlEncode(credID),
		"rawId": b64urlEncode(credID),
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    b64urlEncode(cdJSON),
			"authenticatorData": b64urlEncode(authData),
			"signature":         b64urlEncode(sig),
		},
	})
	return payload
}

func TestPasskeyES256RegistrationAndLogin(t *testing.T) {
	s, now, uid := newUser(t)
	rpID := "panel.example.com"
	origin := "https://panel.example.com"

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	coseKey := cborMap(
		[2][]byte{cborInt(1), cborInt(2)},   // kty: EC2
		[2][]byte{cborInt(3), cborInt(-7)},  // alg: ES256
		[2][]byte{cborInt(-1), cborInt(1)},  // crv: P-256
		[2][]byte{cborInt(-2), cborBytes(pad32(priv.X.Bytes()))},
		[2][]byte{cborInt(-3), cborBytes(pad32(priv.Y.Bytes()))},
	)
	credID := []byte("es256-cred-1")

	optsAny, ctok, err := s.BeginPasskeyRegistration(uid, rpID)
	if err != nil {
		t.Fatal(err)
	}
	opts := optsAny.(creationOptions)
	if opts.RP.ID != rpID || opts.User.Name != "bob" || len(opts.ExcludeCredentials) != 0 {
		t.Fatalf("unexpected creation options: %+v", opts)
	}

	credJSON := buildAttestationCredential(t, opts.Challenge, origin, rpID, credID, coseKey, []string{"internal", "hybrid"})
	info, err := s.FinishPasskeyRegistration(uid, ctok, "MacBook Touch ID", rpID, origin, credJSON)
	if err != nil {
		t.Fatalf("FinishPasskeyRegistration: %v", err)
	}
	if info.Name != "MacBook Touch ID" || info.ID == 0 {
		t.Fatalf("unexpected info: %+v", info)
	}

	// Challenge token cannot be reused.
	if _, err := s.FinishPasskeyRegistration(uid, ctok, "dup", rpID, origin, credJSON); !errors.Is(err, ErrInvalidWebAuthn) {
		t.Errorf("reused challenge: %v", err)
	}

	// Duplicate credential ID fails with ErrConflict.
	optsAny2, ctok2, err := s.BeginPasskeyRegistration(uid, rpID)
	if err != nil {
		t.Fatal(err)
	}
	opts2 := optsAny2.(creationOptions)
	if len(opts2.ExcludeCredentials) != 1 {
		t.Fatalf("expected 1 excluded credential, got %d", len(opts2.ExcludeCredentials))
	}
	dupCred := buildAttestationCredential(t, opts2.Challenge, origin, rpID, credID, coseKey, nil)
	if _, err := s.FinishPasskeyRegistration(uid, ctok2, "Dup", rpID, origin, dupCred); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate cred: %v", err)
	}

	// Password login now requires MFA with method "passkey".
	_, u, err := login(s, "bob", "1.2.3.4", "pw-pw-pw-pw")
	if !errors.Is(err, errMFARequired) || u.PasskeyCount != 1 {
		t.Fatalf("login: u=%+v err=%v", u, err)
	}
	methods, err := s.MFAMethods(uid)
	if err != nil || len(methods) != 1 || methods[0] != "passkey" {
		t.Fatalf("MFAMethods: %v %v", methods, err)
	}

	mt, err := s.IssueMFAToken(uid)
	if err != nil {
		t.Fatal(err)
	}
	reqOptsAny, lctok, err := s.BeginPasskeyLogin(mt, rpID)
	if err != nil {
		t.Fatal(err)
	}
	reqOpts := reqOptsAny.(requestOptions)
	if len(reqOpts.AllowCredentials) != 1 || len(reqOpts.AllowCredentials[0].Transports) != 2 {
		t.Fatalf("unexpected request options: %+v", reqOpts)
	}

	signES256 := func(data []byte) []byte {
		h := sha256.Sum256(data)
		r, ss, err := ecdsa.Sign(rand.Reader, priv, h[:])
		if err != nil {
			t.Fatal(err)
		}
		sig, _ := asn1.Marshal(struct{ R, S *big.Int }{r, ss})
		return sig
	}

	// Bad origin fails.
	badOrigin := buildAssertion(t, reqOpts.Challenge, "https://evil.example.com", rpID, credID, 1, signES256)
	if _, _, err := s.FinishPasskeyLogin(mt, lctok, "1.2.3.4", rpID, origin, badOrigin); !errors.Is(err, ErrInvalidWebAuthn) {
		t.Errorf("bad origin: %v", err)
	}

	// Valid assertion succeeds.
	_, lctok, err = s.BeginPasskeyLogin(mt, rpID)
	if err != nil {
		t.Fatal(err)
	}
	reqOpts = (func() requestOptions {
		o, tok, err := s.BeginPasskeyLogin(mt, rpID)
		if err != nil {
			t.Fatal(err)
		}
		lctok = tok
		return o.(requestOptions)
	})()
	goodAssertion := buildAssertion(t, reqOpts.Challenge, origin, rpID, credID, 5, signES256)
	sessTok, loggedUser, err := s.FinishPasskeyLogin(mt, lctok, "1.2.3.4", rpID, origin, goodAssertion)
	if err != nil {
		t.Fatalf("FinishPasskeyLogin: %v", err)
	}
	if sessTok == "" || loggedUser.PasskeyCount != 1 {
		t.Fatalf("unexpected session/user: %q %+v", sessTok, loggedUser)
	}

	// MFA token is consumed.
	if _, _, err := s.BeginPasskeyLogin(mt, rpID); !errors.Is(err, ErrInvalidMFAToken) {
		t.Errorf("mfa token reuse: %v", err)
	}

	// Sign count regression (cloned authenticator) is rejected.
	mt2, _ := s.IssueMFAToken(uid)
	o2, ct2, _ := s.BeginPasskeyLogin(mt2, rpID)
	cloned := buildAssertion(t, o2.(requestOptions).Challenge, origin, rpID, credID, 3, signES256)
	if _, _, err := s.FinishPasskeyLogin(mt2, ct2, "1.2.3.4", rpID, origin, cloned); !errors.Is(err, ErrInvalidWebAuthn) {
		t.Errorf("cloned sign_count: %v", err)
	}

	// ListPasskeys shows last_used_at set.
	list, err := s.ListPasskeys(uid)
	if err != nil || len(list) != 1 || list[0].LastUsedAt == nil {
		t.Fatalf("ListPasskeys: %+v %v", list, err)
	}

	// DeletePasskey removes it, and plain password login works again.
	if err := s.DeletePasskey(uid, list[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeletePasskey(uid, list[0].ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete twice: %v", err)
	}
	*now = now.Add(time.Minute)
	if tok, u2, err := login(s, "bob", "1.2.3.4", "pw-pw-pw-pw"); err != nil || tok == "" || u2.PasskeyCount != 0 {
		t.Errorf("login after delete: tok=%q u=%+v err=%v", tok, u2, err)
	}
}

func TestPasskeyEdDSARegistrationAndLogin(t *testing.T) {
	s, now, uid := newUser(t)
	rpID := "localhost"
	origin := "http://localhost:8080"

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	coseKey := cborMap(
		[2][]byte{cborInt(1), cborInt(1)},  // kty: OKP
		[2][]byte{cborInt(3), cborInt(-8)}, // alg: EdDSA
		[2][]byte{cborInt(-1), cborInt(6)}, // crv: Ed25519
		[2][]byte{cborInt(-2), cborBytes(pub)},
	)
	credID := []byte("ed25519-cred-1")

	optsAny, ctok, err := s.BeginPasskeyRegistration(uid, rpID)
	if err != nil {
		t.Fatal(err)
	}
	opts := optsAny.(creationOptions)
	credJSON := buildAttestationCredential(t, opts.Challenge, origin, rpID, credID, coseKey, nil)
	if _, err := s.FinishPasskeyRegistration(uid, ctok, "", rpID, origin, credJSON); err != nil {
		t.Fatalf("EdDSA register: %v", err)
	}

	// Also enable TOTP to check MFAMethods returns both.
	enable(t, s, now, uid)
	methods, err := s.MFAMethods(uid)
	if err != nil || len(methods) != 2 || methods[0] != "passkey" || methods[1] != "totp" {
		t.Fatalf("MFAMethods: %v %v", methods, err)
	}

	mt, _ := s.IssueMFAToken(uid)
	reqOptsAny, lctok, err := s.BeginPasskeyLogin(mt, rpID)
	if err != nil {
		t.Fatal(err)
	}
	reqOpts := reqOptsAny.(requestOptions)

	// Invalid signature fails.
	badSig := buildAssertion(t, reqOpts.Challenge, origin, rpID, credID, 0, func(b []byte) []byte {
		return make([]byte, ed25519.SignatureSize)
	})
	if _, _, err := s.FinishPasskeyLogin(mt, lctok, "10.0.0.1", rpID, origin, badSig); !errors.Is(err, ErrInvalidWebAuthn) {
		t.Errorf("bad sig: %v", err)
	}

	// Valid Ed25519 assertion succeeds (sign_count 0 -> 0 is allowed).
	reqOptsAny, lctok, err = s.BeginPasskeyLogin(mt, rpID)
	if err != nil {
		t.Fatal(err)
	}
	reqOpts = reqOptsAny.(requestOptions)
	good := buildAssertion(t, reqOpts.Challenge, origin, rpID, credID, 0, func(b []byte) []byte {
		return ed25519.Sign(priv, b)
	})
	tok, u, err := s.FinishPasskeyLogin(mt, lctok, "10.0.0.1", rpID, origin, good)
	if err != nil || tok == "" || !u.TOTP || u.PasskeyCount != 1 {
		t.Fatalf("EdDSA login: tok=%q u=%+v err=%v", tok, u, err)
	}

	// Authenticate returns structured MFA outcome with token and methods in a single call.
	res, err := s.Authenticate("bob", "10.0.0.1", "pw-pw-pw-pw")
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if !res.MFARequired || res.MFAToken == "" || res.SessionToken != "" {
		t.Fatalf("expected MFA challenge, got %+v", res)
	}
	if len(res.MFAMethods) != 2 || res.MFAMethods[0] != "passkey" || res.MFAMethods[1] != "totp" {
		t.Fatalf("MFAMethods: %v", res.MFAMethods)
	}
}

func TestWebAuthnCryptoStandalone(t *testing.T) {
	// Pure in-process test without SQLite.
	if _, _, err := cborDecode([]byte{0x58, 0x10, 0x01}); err == nil {
		t.Error("expected error on truncated CBOR")
	}
	if _, _, err := extractCOSEPublicKey("not-a-map"); err == nil {
		t.Error("expected error on non-map COSE key")
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	coseKey := cborMap(
		[2][]byte{cborInt(1), cborInt(coseKtyOKP)},
		[2][]byte{cborInt(3), cborInt(coseAlgEdDSA)},
		[2][]byte{cborInt(-1), cborInt(coseCrvEd25519)},
		[2][]byte{cborInt(-2), cborBytes(pub)},
	)
	challenge := []byte("standalone-challenge-32-bytes-!!")
	rpID := "panel.example"
	origin := "https://panel.example"
	credID := []byte("standalone-cred-1")

	credJSON := buildAttestationCredential(t, b64urlEncode(challenge), origin, rpID, credID, coseKey, []string{"internal"})
	reg, err := verifyPasskeyRegistration(challenge, rpID, origin, credJSON)
	if err != nil {
		t.Fatalf("verifyPasskeyRegistration: %v", err)
	}
	if reg.Alg != coseAlgEdDSA || string(reg.CredentialID) != string(credID) {
		t.Fatalf("unexpected registration: %+v", reg)
	}
	if _, err := verifyPasskeyRegistration(challenge, rpID, "https://evil.example", credJSON); !errors.Is(err, ErrInvalidWebAuthn) {
		t.Errorf("bad origin: got %v, want ErrInvalidWebAuthn", err)
	}

	assertJSON := buildAssertion(t, b64urlEncode(challenge), origin, rpID, credID, 5, func(b []byte) []byte {
		return ed25519.Sign(priv, b)
	})
	parsed, err := parsePasskeyAssertion(assertJSON)
	if err != nil {
		t.Fatalf("parsePasskeyAssertion: %v", err)
	}
	newCount, err := verifyPasskeyAssertion(parsed, challenge, rpID, origin, reg.PublicKey, reg.Alg, 4)
	if err != nil || newCount != 5 {
		t.Fatalf("verifyPasskeyAssertion: count=%d err=%v", newCount, err)
	}
	if _, err := verifyPasskeyAssertion(parsed, challenge, rpID, origin, reg.PublicKey, reg.Alg, 5); !errors.Is(err, ErrInvalidWebAuthn) {
		t.Errorf("signCount rollback: got %v, want ErrInvalidWebAuthn", err)
	}
}
