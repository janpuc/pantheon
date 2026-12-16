package auth

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

const (
	defaultChallengeTTL = 5 * time.Minute
	webAuthnTimeoutMs   = 300000
	coseAlgES256        = -7
	coseAlgRS256        = -257
	coseKtyEC2          = 2
	coseKtyRSA          = 3
	coseCrvP256         = 1
	maxCBORDepth        = 16
)

// PasskeyStore defines the persistence subset required by WebAuthnManager (satisfied by *brain.Store).
type PasskeyStore interface {
	CreatePasskeyCredential(ctx context.Context, p *brain.PasskeyCredential) error
	GetPasskeyCredentialByCredID(ctx context.Context, credID string) (*brain.PasskeyCredential, error)
	ListPasskeyCredentials(ctx context.Context, userID string) ([]brain.PasskeyCredential, error)
	UpdatePasskeyUsage(ctx context.Context, id string, signCount uint32) error
	DeletePasskeyCredential(ctx context.Context, id string) error
}

var _ PasskeyStore = (*brain.Store)(nil)

// WebAuthnRP identifies the Relying Party for WebAuthn ceremonies.
type WebAuthnRP struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// WebAuthnUser describes the user account during passkey registration.
type WebAuthnUser struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
}

// PubKeyCredParam specifies an accepted COSE public key algorithm.
type PubKeyCredParam struct {
	Type string `json:"type"`
	Alg  int    `json:"alg"`
}

// AuthenticatorSelection configures passkey authenticator behavior.
type AuthenticatorSelection struct {
	ResidentKey      string `json:"residentKey"`
	UserVerification string `json:"userVerification"`
}

// AllowCredential identifies an existing passkey allowed during login.
type AllowCredential struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// RegisterBeginResponse is the JSON payload returned to start navigator.credentials.create().
type RegisterBeginResponse struct {
	Challenge              string                 `json:"challenge"`
	RP                     WebAuthnRP             `json:"rp"`
	User                   WebAuthnUser           `json:"user"`
	PubKeyCredParams       []PubKeyCredParam      `json:"pubKeyCredParams"`
	Timeout                int                    `json:"timeout"`
	Attestation            string                 `json:"attestation"`
	AuthenticatorSelection AuthenticatorSelection `json:"authenticatorSelection"`
	Extensions             map[string]any         `json:"extensions,omitempty"`
}

// RegisterFinishAttestationResponse carries the authenticator attestation outputs.
type RegisterFinishAttestationResponse struct {
	ClientDataJSON    string `json:"clientDataJSON"`
	AttestationObject string `json:"attestationObject"`
}

// RegisterFinishRequest is the JSON payload sent after navigator.credentials.create() resolves.
type RegisterFinishRequest struct {
	ID                     string                            `json:"id"`
	RawID                  string                            `json:"rawId,omitempty"`
	Type                   string                            `json:"type,omitempty"`
	Name                   string                            `json:"name,omitempty"`
	UserID                 string                            `json:"user_id,omitempty"`
	Response               RegisterFinishAttestationResponse `json:"response"`
	ClientExtensionResults map[string]any                    `json:"clientExtensionResults,omitempty"`
	PRFSupported           bool                              `json:"prf_supported,omitempty"`
}

// LoginBeginResponse is the JSON payload returned to start navigator.credentials.get().
type LoginBeginResponse struct {
	Challenge        string            `json:"challenge"`
	RPID             string            `json:"rpId"`
	Timeout          int               `json:"timeout"`
	UserVerification string            `json:"userVerification"`
	AllowCredentials []AllowCredential `json:"allowCredentials,omitempty"`
	Extensions       map[string]any    `json:"extensions,omitempty"`
}

// LoginFinishAssertionResponse carries the authenticator assertion outputs.
type LoginFinishAssertionResponse struct {
	ClientDataJSON    string `json:"clientDataJSON"`
	AuthenticatorData string `json:"authenticatorData"`
	Signature         string `json:"signature"`
	UserHandle        string `json:"userHandle,omitempty"`
}

// LoginFinishRequest is the JSON payload sent after navigator.credentials.get() resolves.
type LoginFinishRequest struct {
	ID                     string                       `json:"id"`
	RawID                  string                       `json:"rawId,omitempty"`
	Type                   string                       `json:"type,omitempty"`
	Response               LoginFinishAssertionResponse `json:"response"`
	ClientExtensionResults map[string]any               `json:"clientExtensionResults,omitempty"`
}

type webAuthnChallenge struct {
	Kind      string
	UserID    string
	UserName  string
	RPID      string
	Origin    string
	ExpiresAt time.Time
}

// WebAuthnManager manages single-use WebAuthn challenges and pure-Go ES256/RS256
// passkey registration and login verification with PRF extension support.
type WebAuthnManager struct {
	mu           sync.Mutex
	challenges   map[string]webAuthnChallenge
	challengeTTL time.Duration
	now          func() time.Time
}

// NewWebAuthnManager creates a new WebAuthnManager with a 5-minute single-use challenge store.
func NewWebAuthnManager() *WebAuthnManager {
	return &WebAuthnManager{
		challenges:   make(map[string]webAuthnChallenge),
		challengeTTL: defaultChallengeTTL,
		now:          func() time.Time { return time.Now().UTC() },
	}
}

func (m *WebAuthnManager) nowTime() time.Time {
	if m != nil && m.now != nil {
		return m.now()
	}
	return time.Now().UTC()
}

func (m *WebAuthnManager) ttl() time.Duration {
	if m != nil && m.challengeTTL > 0 {
		return m.challengeTTL
	}
	return defaultChallengeTTL
}

func (m *WebAuthnManager) issueChallenge(entry webAuthnChallenge) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate webauthn challenge: %w", err)
	}
	challenge := base64.RawURLEncoding.EncodeToString(raw)
	now := m.nowTime()
	entry.ExpiresAt = now.Add(m.ttl())

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.challenges == nil {
		m.challenges = make(map[string]webAuthnChallenge)
	}
	for k, v := range m.challenges {
		if now.After(v.ExpiresAt) {
			delete(m.challenges, k)
		}
	}
	m.challenges[challenge] = entry
	return challenge, nil
}

func (m *WebAuthnManager) consumeChallenge(challenge, expectedKind string) (webAuthnChallenge, error) {
	key := strings.TrimSpace(challenge)
	if key == "" {
		return webAuthnChallenge{}, errors.New("missing webauthn challenge")
	}
	now := m.nowTime()

	m.mu.Lock()
	entry, ok := m.challenges[key]
	if ok {
		delete(m.challenges, key) // single-use: always consume immediately
	}
	m.mu.Unlock()

	if !ok {
		return webAuthnChallenge{}, errors.New("invalid or already-used webauthn challenge")
	}
	if now.After(entry.ExpiresAt) {
		return webAuthnChallenge{}, errors.New("webauthn challenge expired")
	}
	if entry.Kind != expectedKind {
		return webAuthnChallenge{}, fmt.Errorf("webauthn challenge kind mismatch: got %q, want %q", entry.Kind, expectedKind)
	}
	return entry, nil
}

// BeginRegister starts a WebAuthn passkey registration ceremony with the PRF extension requested.
func (m *WebAuthnManager) BeginRegister(userID, userName, rpID, origin string) (RegisterBeginResponse, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		uid = "operator"
	}
	uname := strings.TrimSpace(userName)
	if uname == "" {
		uname = "Operator"
	}
	rp := strings.TrimSpace(rpID)
	if rp == "" {
		return RegisterBeginResponse{}, errors.New("rpID is required")
	}

	challenge, err := m.issueChallenge(webAuthnChallenge{
		Kind:     "register",
		UserID:   uid,
		UserName: uname,
		RPID:     rp,
		Origin:   strings.TrimSpace(origin),
	})
	if err != nil {
		return RegisterBeginResponse{}, err
	}

	return RegisterBeginResponse{
		Challenge: challenge,
		RP: WebAuthnRP{
			ID:   rp,
			Name: "Pantheon",
		},
		User: WebAuthnUser{
			ID:          base64.RawURLEncoding.EncodeToString([]byte(uid)),
			Name:        uname,
			DisplayName: uname,
		},
		PubKeyCredParams: []PubKeyCredParam{
			{Type: "public-key", Alg: coseAlgES256},
			{Type: "public-key", Alg: coseAlgRS256},
		},
		Timeout:     webAuthnTimeoutMs,
		Attestation: "none",
		AuthenticatorSelection: AuthenticatorSelection{
			ResidentKey:      "preferred",
			UserVerification: "preferred",
		},
		Extensions: map[string]any{
			"prf": map[string]any{},
		},
	}, nil
}

type collectedClientData struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	Origin    string `json:"origin"`
}

// FinishRegister validates the browser attestation response, parses the COSE ES256/RS256 public key,
// and persists the new PasskeyCredential via store.
func (m *WebAuthnManager) FinishRegister(ctx context.Context, store PasskeyStore, req RegisterFinishRequest, expectedRPID, expectedOrigin string) (*brain.PasskeyCredential, error) {
	if store == nil {
		return nil, errors.New("passkey store is required")
	}

	clientDataBytes, err := decodeBase64URL(req.Response.ClientDataJSON)
	if err != nil {
		return nil, fmt.Errorf("decode clientDataJSON: %w", err)
	}
	var clientData collectedClientData
	if err := json.Unmarshal(clientDataBytes, &clientData); err != nil {
		return nil, fmt.Errorf("parse clientDataJSON: %w", err)
	}
	if clientData.Type != "webauthn.create" {
		return nil, fmt.Errorf("unexpected clientData type %q", clientData.Type)
	}

	entry, err := m.consumeChallenge(clientData.Challenge, "register")
	if err != nil {
		return nil, err
	}

	rpID := firstNonEmptyAuth(expectedRPID, entry.RPID)
	origin := firstNonEmptyAuth(expectedOrigin, entry.Origin)
	if rpID == "" {
		return nil, errors.New("expected rpID is required")
	}
	if origin != "" && !strings.EqualFold(strings.TrimSpace(clientData.Origin), strings.TrimSpace(origin)) {
		return nil, fmt.Errorf("origin mismatch: got %q, want %q", clientData.Origin, origin)
	}

	attBytes, err := decodeBase64URL(req.Response.AttestationObject)
	if err != nil {
		return nil, fmt.Errorf("decode attestationObject: %w", err)
	}
	attVal, _, err := decodeCBOR(attBytes, 0, 0)
	if err != nil {
		return nil, fmt.Errorf("decode attestationObject CBOR: %w", err)
	}
	attMap, ok := attVal.(map[any]any)
	if !ok {
		return nil, errors.New("attestationObject must be a CBOR map")
	}
	authDataRaw, ok := attMap["authData"].([]byte)
	if !ok {
		return nil, errors.New("attestationObject missing authData bytes")
	}

	parsedAuth, err := parseRegistrationAuthData(authDataRaw, rpID)
	if err != nil {
		return nil, err
	}

	// Verify the extracted COSE key decodes into a cryptographically valid ES256 or RS256 public key.
	if _, err := ParseCOSEPublicKey(parsedAuth.coseKeyBytes); err != nil {
		return nil, fmt.Errorf("invalid COSE public key: %w", err)
	}

	credIDB64 := base64.RawURLEncoding.EncodeToString(parsedAuth.credentialID)
	if reqID := strings.TrimSpace(req.ID); reqID != "" {
		if rawReqID, decErr := decodeBase64URL(reqID); decErr == nil && !bytes.Equal(rawReqID, parsedAuth.credentialID) {
			return nil, errors.New("credential ID does not match attested credential data")
		}
	}

	prfSupported := req.PRFSupported || extractPRFEnabled(req.ClientExtensionResults)
	cred := &brain.PasskeyCredential{
		UserID:        firstNonEmptyAuth(req.UserID, entry.UserID, "operator"),
		CredentialID:  credIDB64,
		PublicKeyCOSE: parsedAuth.coseKeyBytes,
		SignCount:     parsedAuth.signCount,
		Name:          firstNonEmptyAuth(req.Name, entry.UserName, "Passkey"),
		PRFSupported:  prfSupported,
	}
	if err := store.CreatePasskeyCredential(ctx, cred); err != nil {
		return nil, fmt.Errorf("persist passkey credential: %w", err)
	}
	return cred, nil
}

// BeginLogin starts a WebAuthn passkey assertion ceremony with allowCredentials and a 32-byte PRF eval salt.
func (m *WebAuthnManager) BeginLogin(ctx context.Context, store PasskeyStore, rpID, origin string) (LoginBeginResponse, error) {
	rp := strings.TrimSpace(rpID)
	if rp == "" {
		return LoginBeginResponse{}, errors.New("rpID is required")
	}

	challenge, err := m.issueChallenge(webAuthnChallenge{
		Kind:   "login",
		RPID:   rp,
		Origin: strings.TrimSpace(origin),
	})
	if err != nil {
		return LoginBeginResponse{}, err
	}

	var allow []AllowCredential
	if store != nil {
		creds, err := store.ListPasskeyCredentials(ctx, "")
		if err != nil {
			return LoginBeginResponse{}, fmt.Errorf("list passkey credentials: %w", err)
		}
		allow = make([]AllowCredential, 0, len(creds))
		for _, c := range creds {
			if strings.TrimSpace(c.CredentialID) != "" {
				allow = append(allow, AllowCredential{
					Type: "public-key",
					ID:   c.CredentialID,
				})
			}
		}
	}

	// Deterministic 32-byte per-RP salt so PRF-capable passkeys derive consistent E2EE key material.
	prfSalt := sha256.Sum256([]byte("pantheon-e2ee-prf-v1:" + rp))
	prfSaltB64 := base64.RawURLEncoding.EncodeToString(prfSalt[:])

	return LoginBeginResponse{
		Challenge:        challenge,
		RPID:             rp,
		Timeout:          webAuthnTimeoutMs,
		UserVerification: "preferred",
		AllowCredentials: allow,
		Extensions: map[string]any{
			"prf": map[string]any{
				"eval": map[string]any{
					"first": prfSaltB64,
				},
			},
		},
	}, nil
}

// FinishLogin verifies a WebAuthn assertion signature (ECDSA P-256 or RSA-SHA256), rpIdHash,
// origin, UP flag, and monotonic signCount, then updates usage and returns the authenticated Identity.
func (m *WebAuthnManager) FinishLogin(ctx context.Context, store PasskeyStore, req LoginFinishRequest, expectedRPID, expectedOrigin string) (*Identity, *brain.PasskeyCredential, error) {
	if store == nil {
		return nil, nil, errors.New("passkey store is required")
	}

	clientDataBytes, err := decodeBase64URL(req.Response.ClientDataJSON)
	if err != nil {
		return nil, nil, fmt.Errorf("decode clientDataJSON: %w", err)
	}
	var clientData collectedClientData
	if err := json.Unmarshal(clientDataBytes, &clientData); err != nil {
		return nil, nil, fmt.Errorf("parse clientDataJSON: %w", err)
	}
	if clientData.Type != "webauthn.get" {
		return nil, nil, fmt.Errorf("unexpected clientData type %q", clientData.Type)
	}

	entry, err := m.consumeChallenge(clientData.Challenge, "login")
	if err != nil {
		return nil, nil, err
	}

	rpID := firstNonEmptyAuth(expectedRPID, entry.RPID)
	origin := firstNonEmptyAuth(expectedOrigin, entry.Origin)
	if rpID == "" {
		return nil, nil, errors.New("expected rpID is required")
	}
	if origin != "" && !strings.EqualFold(strings.TrimSpace(clientData.Origin), strings.TrimSpace(origin)) {
		return nil, nil, fmt.Errorf("origin mismatch: got %q, want %q", clientData.Origin, origin)
	}

	authData, err := decodeBase64URL(req.Response.AuthenticatorData)
	if err != nil {
		return nil, nil, fmt.Errorf("decode authenticatorData: %w", err)
	}
	signCount, err := verifyCommonAuthData(authData, rpID)
	if err != nil {
		return nil, nil, err
	}

	credID := firstNonEmptyAuth(req.ID, req.RawID)
	if credID == "" {
		return nil, nil, errors.New("credential id is required")
	}
	cred, err := store.GetPasskeyCredentialByCredID(ctx, credID)
	if err != nil {
		return nil, nil, fmt.Errorf("lookup passkey credential: %w", err)
	}

	pubKey, err := ParseCOSEPublicKey(cred.PublicKeyCOSE)
	if err != nil {
		return nil, nil, fmt.Errorf("parse stored COSE public key: %w", err)
	}

	sigBytes, err := decodeBase64URL(req.Response.Signature)
	if err != nil {
		return nil, nil, fmt.Errorf("decode signature: %w", err)
	}

	clientHash := sha256.Sum256(clientDataBytes)
	signedPayload := make([]byte, 0, len(authData)+len(clientHash))
	signedPayload = append(signedPayload, authData...)
	signedPayload = append(signedPayload, clientHash[:]...)
	digest := sha256.Sum256(signedPayload)

	switch pub := pubKey.(type) {
	case *ecdsa.PublicKey:
		if !ecdsa.VerifyASN1(pub, digest[:], sigBytes) {
			return nil, nil, errors.New("passkey ECDSA signature verification failed")
		}
	case *rsa.PublicKey:
		if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sigBytes); err != nil {
			return nil, nil, fmt.Errorf("passkey RSA signature verification failed: %w", err)
		}
	default:
		return nil, nil, fmt.Errorf("unsupported passkey public key type %T", pubKey)
	}

	// Enforce monotonic signCount when either stored or reported counter is non-zero.
	if (signCount > 0 || cred.SignCount > 0) && signCount <= cred.SignCount {
		return nil, nil, fmt.Errorf("passkey signCount did not advance (%d <= %d)", signCount, cred.SignCount)
	}

	if err := store.UpdatePasskeyUsage(ctx, cred.ID, signCount); err != nil {
		return nil, nil, fmt.Errorf("update passkey usage: %w", err)
	}
	now := m.nowTime()
	cred.SignCount = signCount
	cred.LastUsedAt = &now

	id := &Identity{
		Subject: cred.UserID,
		Name:    cred.Name,
		Method:  "passkey",
	}
	return id, cred, nil
}

type parsedRegAuthData struct {
	signCount    uint32
	credentialID []byte
	coseKeyBytes []byte
}

func verifyCommonAuthData(authData []byte, expectedRPID string) (uint32, error) {
	if len(authData) < 37 {
		return 0, fmt.Errorf("authenticatorData too short: %d bytes", len(authData))
	}
	expectedHash := sha256.Sum256([]byte(expectedRPID))
	if !hmac.Equal(authData[:32], expectedHash[:]) {
		return 0, errors.New("rpIdHash mismatch")
	}
	flags := authData[32]
	if flags&0x01 == 0 {
		return 0, errors.New("user present (UP) flag is not set")
	}
	signCount := binary.BigEndian.Uint32(authData[33:37])
	return signCount, nil
}

func parseRegistrationAuthData(authData []byte, expectedRPID string) (parsedRegAuthData, error) {
	signCount, err := verifyCommonAuthData(authData, expectedRPID)
	if err != nil {
		return parsedRegAuthData{}, err
	}
	flags := authData[32]
	if flags&0x40 == 0 {
		return parsedRegAuthData{}, errors.New("attested credential data (AT) flag is not set")
	}
	// Attested credential data starts at byte 37: 16-byte AAGUID + 2-byte credID length.
	if len(authData) < 55 {
		return parsedRegAuthData{}, errors.New("authenticatorData truncated before credential ID length")
	}
	credIDLen := int(binary.BigEndian.Uint16(authData[53:55]))
	if credIDLen == 0 || len(authData) < 55+credIDLen+1 {
		return parsedRegAuthData{}, errors.New("authenticatorData truncated before COSE public key")
	}
	credID := append([]byte(nil), authData[55:55+credIDLen]...)
	coseStart := 55 + credIDLen

	_, coseEnd, err := decodeCBOR(authData, coseStart, 0)
	if err != nil {
		return parsedRegAuthData{}, fmt.Errorf("parse COSE key boundary in authData: %w", err)
	}
	coseBytes := append([]byte(nil), authData[coseStart:coseEnd]...)
	return parsedRegAuthData{
		signCount:    signCount,
		credentialID: credID,
		coseKeyBytes: coseBytes,
	}, nil
}

// ParseCOSEPublicKey decodes a CBOR-encoded COSE public key (ES256 P-256 or RS256 RSA)
// into a standard library *ecdsa.PublicKey or *rsa.PublicKey.
func ParseCOSEPublicKey(coseBytes []byte) (crypto.PublicKey, error) {
	val, _, err := decodeCBOR(coseBytes, 0, 0)
	if err != nil {
		return nil, fmt.Errorf("decode COSE CBOR: %w", err)
	}
	m, ok := val.(map[any]any)
	if !ok {
		return nil, errors.New("COSE key must be a CBOR map")
	}

	kty, ok := cborInt(m[int64(1)])
	if !ok {
		return nil, errors.New("COSE key missing kty (1)")
	}
	alg, ok := cborInt(m[int64(3)])
	if !ok {
		return nil, errors.New("COSE key missing alg (3)")
	}

	switch kty {
	case coseKtyEC2:
		if alg != coseAlgES256 {
			return nil, fmt.Errorf("unsupported EC2 alg %d (only ES256/-7 supported)", alg)
		}
		crv, ok := cborInt(m[int64(-1)])
		if !ok || crv != coseCrvP256 {
			return nil, fmt.Errorf("unsupported EC2 curve %d (only P-256/1 supported)", crv)
		}
		xBytes, okX := m[int64(-2)].([]byte)
		yBytes, okY := m[int64(-3)].([]byte)
		if !okX || !okY || len(xBytes) == 0 || len(yBytes) == 0 || len(xBytes) > 32 || len(yBytes) > 32 {
			return nil, errors.New("invalid EC2 P-256 coordinates")
		}
		uncompressed := make([]byte, 65)
		uncompressed[0] = 0x04
		copy(uncompressed[1+32-len(xBytes):33], xBytes)
		copy(uncompressed[33+32-len(yBytes):65], yBytes)
		if _, err := ecdh.P256().NewPublicKey(uncompressed); err != nil {
			return nil, fmt.Errorf("EC2 public key point is not on P-256: %w", err)
		}
		return &ecdsa.PublicKey{
			Curve: elliptic.P256(),
			X:     new(big.Int).SetBytes(uncompressed[1:33]),
			Y:     new(big.Int).SetBytes(uncompressed[33:65]),
		}, nil

	case coseKtyRSA:
		if alg != coseAlgRS256 {
			return nil, fmt.Errorf("unsupported RSA alg %d (only RS256/-257 supported)", alg)
		}
		nBytes, okN := m[int64(-1)].([]byte)
		eBytes, okE := m[int64(-2)].([]byte)
		if !okN || !okE || len(nBytes) < 128 || len(eBytes) == 0 || len(eBytes) > 8 {
			return nil, errors.New("invalid RSA COSE key parameters")
		}
		eBig := new(big.Int).SetBytes(eBytes)
		if !eBig.IsInt64() {
			return nil, errors.New("RSA exponent overflow")
		}
		eVal := eBig.Int64()
		if eVal < 3 || eVal > math.MaxInt32 || eVal%2 == 0 {
			return nil, fmt.Errorf("invalid RSA public exponent %d", eVal)
		}
		nBig := new(big.Int).SetBytes(nBytes)
		if nBig.BitLen() < 1024 {
			return nil, fmt.Errorf("RSA modulus too small: %d bits", nBig.BitLen())
		}
		return &rsa.PublicKey{
			N: nBig,
			E: int(eVal),
		}, nil

	default:
		return nil, fmt.Errorf("unsupported COSE key type %d", kty)
	}
}

func cborInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case uint64:
		if x > math.MaxInt64 {
			return 0, false
		}
		return int64(x), true
	default:
		return 0, false
	}
}

func extractPRFEnabled(ext map[string]any) bool {
	if ext == nil {
		return false
	}
	prfRaw, ok := ext["prf"]
	if !ok {
		return false
	}
	prfMap, ok := prfRaw.(map[string]any)
	if !ok {
		return false
	}
	enabled, _ := prfMap["enabled"].(bool)
	return enabled
}

func decodeBase64URL(s string) ([]byte, error) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return nil, errors.New("empty base64url value")
	}
	if b, err := base64.RawURLEncoding.DecodeString(trimmed); err == nil {
		return b, nil
	}
	if b, err := base64.URLEncoding.DecodeString(trimmed); err == nil {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(trimmed); err == nil {
		return b, nil
	}
	return base64.StdEncoding.DecodeString(trimmed)
}

func firstNonEmptyAuth(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// --- Minimal Pure-Go CBOR Decoder (RFC 8949 subset for WebAuthn attestationObject & COSE keys) ---

func decodeCBOR(data []byte, offset, depth int) (any, int, error) {
	if depth > maxCBORDepth {
		return nil, offset, errors.New("CBOR nesting depth exceeded")
	}
	if offset >= len(data) {
		return nil, offset, errors.New("unexpected end of CBOR data")
	}

	ib := data[offset]
	major := ib >> 5
	ai := ib & 0x1f
	offset++

	readUint := func() (uint64, error) {
		switch {
		case ai < 24:
			return uint64(ai), nil
		case ai == 24:
			if offset+1 > len(data) {
				return 0, errors.New("truncated CBOR uint8")
			}
			v := uint64(data[offset])
			offset++
			return v, nil
		case ai == 25:
			if offset+2 > len(data) {
				return 0, errors.New("truncated CBOR uint16")
			}
			v := uint64(binary.BigEndian.Uint16(data[offset : offset+2]))
			offset += 2
			return v, nil
		case ai == 26:
			if offset+4 > len(data) {
				return 0, errors.New("truncated CBOR uint32")
			}
			v := uint64(binary.BigEndian.Uint32(data[offset : offset+4]))
			offset += 4
			return v, nil
		case ai == 27:
			if offset+8 > len(data) {
				return 0, errors.New("truncated CBOR uint64")
			}
			v := binary.BigEndian.Uint64(data[offset : offset+8])
			offset += 8
			return v, nil
		default:
			return 0, fmt.Errorf("unsupported CBOR additional info %d", ai)
		}
	}

	switch major {
	case 0: // unsigned integer
		u, err := readUint()
		if err != nil {
			return nil, offset, err
		}
		if u <= math.MaxInt64 {
			return int64(u), offset, nil
		}
		return u, offset, nil

	case 1: // negative integer (-1 - u)
		u, err := readUint()
		if err != nil {
			return nil, offset, err
		}
		if u > math.MaxInt64 {
			return nil, offset, errors.New("CBOR negative integer overflow")
		}
		return -1 - int64(u), offset, nil

	case 2: // byte string
		if ai == 31 {
			var out []byte
			for {
				if offset >= len(data) {
					return nil, offset, errors.New("unterminated indefinite CBOR byte string")
				}
				if data[offset] == 0xff {
					offset++
					return out, offset, nil
				}
				chunk, next, err := decodeCBOR(data, offset, depth+1)
				if err != nil {
					return nil, next, err
				}
				cb, ok := chunk.([]byte)
				if !ok {
					return nil, next, errors.New("non-bytes chunk in indefinite CBOR byte string")
				}
				out = append(out, cb...)
				offset = next
			}
		}
		n, err := readUint()
		if err != nil {
			return nil, offset, err
		}
		if n > uint64(len(data)-offset) {
			return nil, offset, errors.New("CBOR byte string length exceeds buffer")
		}
		b := append([]byte(nil), data[offset:offset+int(n)]...)
		return b, offset + int(n), nil

	case 3: // text string
		if ai == 31 {
			var sb strings.Builder
			for {
				if offset >= len(data) {
					return nil, offset, errors.New("unterminated indefinite CBOR text string")
				}
				if data[offset] == 0xff {
					offset++
					return sb.String(), offset, nil
				}
				chunk, next, err := decodeCBOR(data, offset, depth+1)
				if err != nil {
					return nil, next, err
				}
				cs, ok := chunk.(string)
				if !ok {
					return nil, next, errors.New("non-text chunk in indefinite CBOR text string")
				}
				sb.WriteString(cs)
				offset = next
			}
		}
		n, err := readUint()
		if err != nil {
			return nil, offset, err
		}
		if n > uint64(len(data)-offset) {
			return nil, offset, errors.New("CBOR text string length exceeds buffer")
		}
		s := string(data[offset : offset+int(n)])
		return s, offset + int(n), nil

	case 4: // array
		if ai == 31 {
			var arr []any
			for {
				if offset >= len(data) {
					return nil, offset, errors.New("unterminated indefinite CBOR array")
				}
				if data[offset] == 0xff {
					offset++
					return arr, offset, nil
				}
				item, next, err := decodeCBOR(data, offset, depth+1)
				if err != nil {
					return nil, next, err
				}
				arr = append(arr, item)
				offset = next
			}
		}
		n, err := readUint()
		if err != nil {
			return nil, offset, err
		}
		if n > uint64(len(data)-offset) {
			return nil, offset, errors.New("CBOR array length exceeds remaining bytes")
		}
		arr := make([]any, 0, int(n))
		for i := uint64(0); i < n; i++ {
			item, next, err := decodeCBOR(data, offset, depth+1)
			if err != nil {
				return nil, next, err
			}
			arr = append(arr, item)
			offset = next
		}
		return arr, offset, nil

	case 5: // map
		out := make(map[any]any)
		if ai == 31 {
			for {
				if offset >= len(data) {
					return nil, offset, errors.New("unterminated indefinite CBOR map")
				}
				if data[offset] == 0xff {
					offset++
					return out, offset, nil
				}
				k, next, err := decodeCBOR(data, offset, depth+1)
				if err != nil {
					return nil, next, err
				}
				v, next2, err := decodeCBOR(data, next, depth+1)
				if err != nil {
					return nil, next2, err
				}
				if isComparableCBORKey(k) {
					out[k] = v
				}
				offset = next2
			}
		}
		n, err := readUint()
		if err != nil {
			return nil, offset, err
		}
		if n > uint64(len(data)-offset) {
			return nil, offset, errors.New("CBOR map length exceeds remaining bytes")
		}
		for i := uint64(0); i < n; i++ {
			k, next, err := decodeCBOR(data, offset, depth+1)
			if err != nil {
				return nil, next, err
			}
			v, next2, err := decodeCBOR(data, next, depth+1)
			if err != nil {
				return nil, next2, err
			}
			if isComparableCBORKey(k) {
				out[k] = v
			}
			offset = next2
		}
		return out, offset, nil

	case 6: // semantic tag: read tag number and decode tagged item
		if _, err := readUint(); err != nil {
			return nil, offset, err
		}
		return decodeCBOR(data, offset, depth+1)

	case 7: // simple values and floats
		switch ai {
		case 20:
			return false, offset, nil
		case 21:
			return true, offset, nil
		case 22, 23:
			return nil, offset, nil
		case 24:
			if offset+1 > len(data) {
				return nil, offset, errors.New("truncated CBOR simple value")
			}
			return data[offset], offset + 1, nil
		case 25:
			if offset+2 > len(data) {
				return nil, offset, errors.New("truncated CBOR float16")
			}
			return binary.BigEndian.Uint16(data[offset : offset+2]), offset + 2, nil
		case 26:
			if offset+4 > len(data) {
				return nil, offset, errors.New("truncated CBOR float32")
			}
			return math.Float32frombits(binary.BigEndian.Uint32(data[offset : offset+4])), offset + 4, nil
		case 27:
			if offset+8 > len(data) {
				return nil, offset, errors.New("truncated CBOR float64")
			}
			return math.Float64frombits(binary.BigEndian.Uint64(data[offset : offset+8])), offset + 8, nil
		default:
			if ai < 20 {
				return ai, offset, nil
			}
			return nil, offset, fmt.Errorf("unsupported CBOR simple additional info %d", ai)
		}

	default:
		return nil, offset, fmt.Errorf("unsupported CBOR major type %d", major)
	}
}

func isComparableCBORKey(k any) bool {
	switch k.(type) {
	case int64, uint64, string, bool:
		return true
	default:
		return false
	}
}
