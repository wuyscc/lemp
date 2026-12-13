package auth

import (
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"errors"
	"strings"
	"time"
)

const (
	webauthnChallengeTTL = 5 * time.Minute
	webauthnTimeoutMS    = 300000
	webauthnRPName       = "meow-panel"
)

// PasskeyInfo describes a registered passkey without exposing its public key.
type PasskeyInfo struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

type credDescriptor struct {
	Type       string   `json:"type"`
	ID         string   `json:"id"`
	Transports []string `json:"transports,omitempty"`
}

type creationOptions struct {
	Challenge              string           `json:"challenge"`
	RP                     rpEntity         `json:"rp"`
	User                   userEntity       `json:"user"`
	PubKeyCredParams       []pubKeyCredType `json:"pubKeyCredParams"`
	Timeout                int              `json:"timeout"`
	Attestation            string           `json:"attestation"`
	AuthenticatorSelection authSelection    `json:"authenticatorSelection"`
	ExcludeCredentials     []credDescriptor `json:"excludeCredentials"`
}

type rpEntity struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}

type userEntity struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
}

type pubKeyCredType struct {
	Type string `json:"type"`
	Alg  int    `json:"alg"`
}

type authSelection struct {
	ResidentKey      string `json:"residentKey"`
	UserVerification string `json:"userVerification"`
}

type requestOptions struct {
	Challenge        string           `json:"challenge"`
	RPID             string           `json:"rpId"`
	Timeout          int              `json:"timeout"`
	UserVerification string           `json:"userVerification"`
	AllowCredentials []credDescriptor `json:"allowCredentials"`
}

func mfaMethodsList(totpEnabled bool, passkeys int) []string {
	methods := make([]string, 0, 2)
	if passkeys > 0 {
		methods = append(methods, "passkey")
	}
	if totpEnabled {
		methods = append(methods, "totp")
	}
	return methods
}

// MFAMethods returns the enabled second-factor methods for userID ("passkey", "totp").
func (s *Service) MFAMethods(userID int64) ([]string, error) {
	var totpEnabled bool
	var passkeys int
	err := s.db.QueryRow(`SELECT totp_enabled, (SELECT COUNT(*) FROM passkeys p WHERE p.user_id = users.id)
		FROM users WHERE id = ?`, userID).Scan(&totpEnabled, &passkeys)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	return mfaMethodsList(totpEnabled, passkeys), nil
}

// ListPasskeys returns all registered passkeys for userID, newest first.
func (s *Service) ListPasskeys(userID int64) ([]PasskeyInfo, error) {
	rows, err := s.db.Query(`SELECT id, name, created_at, last_used_at FROM passkeys
		WHERE user_id = ? ORDER BY created_at DESC, id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PasskeyInfo{}
	for rows.Next() {
		var p PasskeyInfo
		var created int64
		var lastUsed sql.NullInt64
		if err := rows.Scan(&p.ID, &p.Name, &created, &lastUsed); err != nil {
			return nil, err
		}
		p.CreatedAt = time.Unix(created, 0).UTC()
		p.LastUsedAt = unixPtr(lastUsed)
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeletePasskey removes one passkey owned by userID; ErrNotFound if missing.
func (s *Service) DeletePasskey(userID, passkeyID int64) error {
	res, err := s.db.Exec(`DELETE FROM passkeys WHERE id = ? AND user_id = ?`, passkeyID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) issueWebAuthnChallenge(userID int64, kind string) (challenge []byte, token string, err error) {
	challenge = make([]byte, 32)
	if _, err := rand.Read(challenge); err != nil {
		return nil, "", err
	}
	token, err = randToken(32)
	if err != nil {
		return nil, "", err
	}
	now := s.now().Unix()
	s.db.Exec(`DELETE FROM webauthn_challenges WHERE expires_at <= ?`, now)
	_, err = s.db.Exec(`INSERT INTO webauthn_challenges (token_hash, user_id, kind, challenge, expires_at) VALUES (?, ?, ?, ?, ?)`,
		tokenHash(token), userID, kind, challenge, now+int64(webauthnChallengeTTL/time.Second))
	if err != nil {
		return nil, "", err
	}
	return challenge, token, nil
}

func (s *Service) consumeWebAuthnChallenge(token string, userID int64, kind string) ([]byte, error) {
	now := s.now().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var challenge []byte
	err = tx.QueryRow(`SELECT challenge FROM webauthn_challenges
		WHERE token_hash = ? AND user_id = ? AND kind = ? AND expires_at > ?`,
		tokenHash(token), userID, kind, now).Scan(&challenge)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvalidWebAuthn
	} else if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM webauthn_challenges WHERE token_hash = ?`, tokenHash(token)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return challenge, nil
}

// BeginPasskeyRegistration creates WebAuthn PublicKeyCredentialCreationOptions and a challenge token.
func (s *Service) BeginPasskeyRegistration(userID int64, rpID string) (any, string, error) {
	var username string
	err := s.db.QueryRow(`SELECT username FROM users WHERE id = ?`, userID).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	} else if err != nil {
		return nil, "", err
	}
	rows, err := s.db.Query(`SELECT credential_id FROM passkeys WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	exclude := []credDescriptor{}
	for rows.Next() {
		var cid []byte
		if err := rows.Scan(&cid); err != nil {
			return nil, "", err
		}
		exclude = append(exclude, credDescriptor{Type: "public-key", ID: b64urlEncode(cid)})
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	challenge, token, err := s.issueWebAuthnChallenge(userID, "register")
	if err != nil {
		return nil, "", err
	}
	var uidBuf [8]byte
	binary.BigEndian.PutUint64(uidBuf[:], uint64(userID))
	opts := creationOptions{
		Challenge: b64urlEncode(challenge),
		RP:        rpEntity{Name: webauthnRPName, ID: rpID},
		User: userEntity{
			ID:          b64urlEncode(uidBuf[:]),
			Name:        username,
			DisplayName: username,
		},
		PubKeyCredParams: []pubKeyCredType{
			{Type: "public-key", Alg: coseAlgES256},
			{Type: "public-key", Alg: coseAlgEdDSA},
		},
		Timeout:     webauthnTimeoutMS,
		Attestation: "none",
		AuthenticatorSelection: authSelection{
			ResidentKey:      "preferred",
			UserVerification: "preferred",
		},
		ExcludeCredentials: exclude,
	}
	return opts, token, nil
}

// FinishPasskeyRegistration verifies a WebAuthn registration credential and stores the passkey.
func (s *Service) FinishPasskeyRegistration(userID int64, challengeToken, name, rpID, origin string, credJSON []byte) (PasskeyInfo, error) {
	challenge, err := s.consumeWebAuthnChallenge(challengeToken, userID, "register")
	if err != nil {
		return PasskeyInfo{}, err
	}
	reg, err := verifyPasskeyRegistration(challenge, rpID, origin, credJSON)
	if err != nil {
		return PasskeyInfo{}, err
	}

	name = strings.TrimSpace(name)
	if name == "" {
		name = "Passkey"
	}
	transports := strings.Join(reg.Transports, ",")
	now := s.now().Unix()
	res, err := s.db.Exec(`INSERT INTO passkeys (user_id, credential_id, public_key, alg, sign_count, name, transports, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		userID, reg.CredentialID, reg.PublicKey, reg.Alg, reg.SignCount, name, transports, now)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return PasskeyInfo{}, ErrConflict
		}
		return PasskeyInfo{}, err
	}
	id, _ := res.LastInsertId()
	return PasskeyInfo{
		ID:        id,
		Name:      name,
		CreatedAt: time.Unix(now, 0).UTC(),
	}, nil
}

// BeginPasskeyLogin creates WebAuthn PublicKeyCredentialRequestOptions for an active MFA login.
func (s *Service) BeginPasskeyLogin(mfaToken, rpID string) (any, string, error) {
	now := s.now().Unix()
	var userID int64
	err := s.db.QueryRow(`SELECT m.user_id FROM mfa_tokens m JOIN users u ON u.id = m.user_id
		WHERE m.token_hash = ? AND m.expires_at > ? AND u.disabled = 0`, tokenHash(mfaToken), now).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrInvalidMFAToken
	} else if err != nil {
		return nil, "", err
	}
	rows, err := s.db.Query(`SELECT credential_id, transports FROM passkeys WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	allow := []credDescriptor{}
	for rows.Next() {
		var cid []byte
		var transports string
		if err := rows.Scan(&cid, &transports); err != nil {
			return nil, "", err
		}
		desc := credDescriptor{Type: "public-key", ID: b64urlEncode(cid)}
		if transports != "" {
			desc.Transports = strings.Split(transports, ",")
		}
		allow = append(allow, desc)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	if len(allow) == 0 {
		return nil, "", ErrNotFound
	}
	challenge, token, err := s.issueWebAuthnChallenge(userID, "login")
	if err != nil {
		return nil, "", err
	}
	opts := requestOptions{
		Challenge:        b64urlEncode(challenge),
		RPID:             rpID,
		Timeout:          webauthnTimeoutMS,
		UserVerification: "preferred",
		AllowCredentials: allow,
	}
	return opts, token, nil
}

// FinishPasskeyLogin verifies a WebAuthn assertion and completes the MFA login by issuing a session.
func (s *Service) FinishPasskeyLogin(mfaToken, challengeToken, ip, rpID, origin string, assertionJSON []byte) (string, *User, error) {
	return s.completeMFA(mfaToken, ip, func(u *User, now int64) error {
		challenge, err := s.consumeWebAuthnChallenge(challengeToken, u.ID, "login")
		if err != nil {
			return ErrInvalidWebAuthn
		}
		assertion, err := parsePasskeyAssertion(assertionJSON)
		if err != nil {
			return err
		}

		var passkeyID int64
		var pubKey []byte
		var alg int
		var storedCount uint32
		err = s.db.QueryRow(`SELECT id, public_key, alg, sign_count FROM passkeys WHERE user_id = ? AND credential_id = ?`,
			u.ID, assertion.CredentialID).Scan(&passkeyID, &pubKey, &alg, &storedCount)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalidWebAuthn
		} else if err != nil {
			return err
		}

		newCount, err := verifyPasskeyAssertion(assertion, challenge, rpID, origin, pubKey, alg, storedCount)
		if err != nil {
			return err
		}

		if _, err := s.db.Exec(`UPDATE passkeys SET sign_count = ?, last_used_at = ? WHERE id = ?`,
			newCount, now, passkeyID); err != nil {
			return err
		}
		return nil
	})
}
