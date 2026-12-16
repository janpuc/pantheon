package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

func openTestPasskeyStore(t *testing.T) *brain.Store {
	t.Helper()
	tmp := t.TempDir()
	store, err := brain.OpenStore(context.Background(), brain.DriverSQLite, filepath.Join(tmp, "auth.db"), filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// --- Minimal CBOR encoder helpers for constructing authentic WebAuthn test fixtures ---

func cborWriteHeader(buf *[]byte, major byte, n uint64) {
	prefix := major << 5
	switch {
	case n < 24:
		*buf = append(*buf, prefix|byte(n))
	case n <= 0xff:
		*buf = append(*buf, prefix|24, byte(n))
	case n <= 0xffff:
		*buf = append(*buf, prefix|25, byte(n>>8), byte(n))
	case n <= 0xffffffff:
		*buf = append(*buf, prefix|26, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	default:
		b := make([]byte, 8)
		binary.BigEndian.PutUint64(b, n)
		*buf = append(*buf, prefix|27)
		*buf = append(*buf, b...)
	}
}

func cborEncodeInt(buf *[]byte, v int64) {
	if v >= 0 {
		cborWriteHeader(buf, 0, uint64(v))
		return
	}
	cborWriteHeader(buf, 1, uint64(-1-v))
}

func cborEncodeBytes(buf *[]byte, b []byte) {
	cborWriteHeader(buf, 2, uint64(len(b)))
	*buf = append(*buf, b...)
}

func cborEncodeText(buf *[]byte, s string) {
	cborWriteHeader(buf, 3, uint64(len(s)))
	*buf = append(*buf, s...)
}

func encodeCOSEEC2(pub *ecdsa.PublicKey) []byte {
	xBytes := make([]byte, 32)
	yBytes := make([]byte, 32)
	pub.X.FillBytes(xBytes)
	pub.Y.FillBytes(yBytes)

	var buf []byte
	cborWriteHeader(&buf, 5, 5) // 5 map entries
	cborEncodeInt(&buf, 1)
	cborEncodeInt(&buf, coseKtyEC2)
	cborEncodeInt(&buf, 3)
	cborEncodeInt(&buf, coseAlgES256)
	cborEncodeInt(&buf, -1)
	cborEncodeInt(&buf, coseCrvP256)
	cborEncodeInt(&buf, -2)
	cborEncodeBytes(&buf, xBytes)
	cborEncodeInt(&buf, -3)
	cborEncodeBytes(&buf, yBytes)
	return buf
}

func encodeCOSERSA(pub *rsa.PublicKey) []byte {
	eBuf := make([]byte, 4)
	binary.BigEndian.PutUint32(eBuf, uint32(pub.E))
	for len(eBuf) > 1 && eBuf[0] == 0 {
		eBuf = eBuf[1:]
	}

	var buf []byte
	cborWriteHeader(&buf, 5, 4) // 4 map entries
	cborEncodeInt(&buf, 1)
	cborEncodeInt(&buf, coseKtyRSA)
	cborEncodeInt(&buf, 3)
	cborEncodeInt(&buf, coseAlgRS256)
	cborEncodeInt(&buf, -1)
	cborEncodeBytes(&buf, pub.N.Bytes())
	cborEncodeInt(&buf, -2)
	cborEncodeBytes(&buf, eBuf)
	return buf
}

func buildAttestationObject(rpID string, flags byte, signCount uint32, credID, coseKey []byte, appendExt bool) []byte {
	rpHash := sha256.Sum256([]byte(rpID))
	var authData []byte
	authData = append(authData, rpHash[:]...)
	authData = append(authData, flags)
	var sc [4]byte
	binary.BigEndian.PutUint32(sc[:], signCount)
	authData = append(authData, sc[:]...)
	authData = append(authData, make([]byte, 16)...) // AAGUID
	var cidLen [2]byte
	binary.BigEndian.PutUint16(cidLen[:], uint16(len(credID)))
	authData = append(authData, cidLen[:]...)
	authData = append(authData, credID...)
	authData = append(authData, coseKey...)
	if appendExt {
		// Append a trailing CBOR extension map to verify COSE boundary slicing!
		cborWriteHeader(&authData, 5, 1)
		cborEncodeText(&authData, "credProtect")
		cborEncodeInt(&authData, 2)
	}

	var att []byte
	cborWriteHeader(&att, 5, 3)
	cborEncodeText(&att, "fmt")
	cborEncodeText(&att, "none")
	cborEncodeText(&att, "attStmt")
	cborWriteHeader(&att, 5, 0)
	cborEncodeText(&att, "authData")
	cborEncodeBytes(&att, authData)
	return att
}

func buildAssertionAuthData(rpID string, flags byte, signCount uint32) []byte {
	rpHash := sha256.Sum256([]byte(rpID))
	var authData []byte
	authData = append(authData, rpHash[:]...)
	authData = append(authData, flags)
	var sc [4]byte
	binary.BigEndian.PutUint32(sc[:], signCount)
	authData = append(authData, sc[:]...)
	return authData
}

func TestWebAuthnES256RoundTripTamperAndSessionCookie(t *testing.T) {
	ctx := context.Background()
	store := openTestPasskeyStore(t)
	mgr := NewWebAuthnManager()

	const rpID = "pantheon.example.com"
	const origin = "https://pantheon.example.com"

	// 1. BeginRegister
	regBegin, err := mgr.BeginRegister("alice", "Alice Key", rpID, origin)
	if err != nil {
		t.Fatalf("BeginRegister: %v", err)
	}
	if regBegin.Challenge == "" || regBegin.RP.ID != rpID {
		t.Fatalf("unexpected BeginRegister response: %+v", regBegin)
	}
	if _, ok := regBegin.Extensions["prf"]; !ok {
		t.Fatalf("expected prf extension in BeginRegister: %+v", regBegin.Extensions)
	}

	// Generate real P-256 authenticator key pair.
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey P-256: %v", err)
	}
	credIDRaw := []byte("passkey-cred-id-es256-001")
	credIDB64 := base64.RawURLEncoding.EncodeToString(credIDRaw)

	clientDataReg, _ := json.Marshal(map[string]any{
		"type":      "webauthn.create",
		"challenge": regBegin.Challenge,
		"origin":    origin,
	})
	attObj := buildAttestationObject(rpID, 0x41|0x80, 1, credIDRaw, encodeCOSEEC2(&priv.PublicKey), true)

	regReq := RegisterFinishRequest{
		ID:   credIDB64,
		Name: "MacBook Touch ID",
		Response: RegisterFinishAttestationResponse{
			ClientDataJSON:    base64.RawURLEncoding.EncodeToString(clientDataReg),
			AttestationObject: base64.RawURLEncoding.EncodeToString(attObj),
		},
		ClientExtensionResults: map[string]any{
			"prf": map[string]any{"enabled": true},
		},
	}

	cred, err := mgr.FinishRegister(ctx, store, regReq, rpID, origin)
	if err != nil {
		t.Fatalf("FinishRegister: %v", err)
	}
	if cred.CredentialID != credIDB64 || !cred.PRFSupported || cred.SignCount != 1 || cred.UserID != "alice" {
		t.Fatalf("unexpected persisted credential: %+v", cred)
	}

	// Replaying the same registration challenge must fail.
	if _, err := mgr.FinishRegister(ctx, store, regReq, rpID, origin); err == nil {
		t.Fatal("expected registration challenge replay to fail")
	}

	// 2. BeginLogin
	loginBegin, err := mgr.BeginLogin(ctx, store, rpID, origin)
	if err != nil {
		t.Fatalf("BeginLogin: %v", err)
	}
	if len(loginBegin.AllowCredentials) != 1 || loginBegin.AllowCredentials[0].ID != credIDB64 {
		t.Fatalf("unexpected allowCredentials: %+v", loginBegin.AllowCredentials)
	}
	prfMap := loginBegin.Extensions["prf"].(map[string]any)
	evalMap := prfMap["eval"].(map[string]any)
	saltRaw, err := base64.RawURLEncoding.DecodeString(evalMap["first"].(string))
	if err != nil || len(saltRaw) != 32 {
		t.Fatalf("expected 32-byte base64url PRF salt, err=%v len=%d", err, len(saltRaw))
	}

	// Helper to sign an assertion.
	makeLoginReq := func(challenge, reqOrigin, reqRPID string, flags byte, signCount uint32, tamperSig bool) LoginFinishRequest {
		cd, _ := json.Marshal(map[string]any{
			"type":      "webauthn.get",
			"challenge": challenge,
			"origin":    reqOrigin,
		})
		ad := buildAssertionAuthData(reqRPID, flags, signCount)
		cdHash := sha256.Sum256(cd)
		signed := append(append([]byte(nil), ad...), cdHash[:]...)
		digest := sha256.Sum256(signed)
		sig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
		if err != nil {
			t.Fatalf("SignASN1: %v", err)
		}
		if tamperSig {
			sig[len(sig)-1] ^= 0xff
		}
		return LoginFinishRequest{
			ID: credIDB64,
			Response: LoginFinishAssertionResponse{
				ClientDataJSON:    base64.RawURLEncoding.EncodeToString(cd),
				AuthenticatorData: base64.RawURLEncoding.EncodeToString(ad),
				Signature:         base64.RawURLEncoding.EncodeToString(sig),
			},
		}
	}

	// 3. Valid FinishLogin (signCount 2 > 1).
	id, updatedCred, err := mgr.FinishLogin(ctx, store, makeLoginReq(loginBegin.Challenge, origin, rpID, 0x05, 2, false), rpID, origin)
	if err != nil {
		t.Fatalf("FinishLogin valid: %v", err)
	}
	if id.Subject != "alice" || id.Method != "passkey" || updatedCred.SignCount != 2 || updatedCred.LastUsedAt == nil {
		t.Fatalf("unexpected login result: id=%+v cred=%+v", id, updatedCred)
	}

	// 4. IssueSessionCookie integration with Authenticator.Middleware.
	authenticator, err := New(ctx, Config{Mode: "token", BearerToken: "secret-tok", SessionKey: "test-session-key"})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	cookieRec := httptest.NewRecorder()
	authenticator.IssueSessionCookie(cookieRec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/passkey/login/finish", nil), id)
	cookies := cookieRec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("IssueSessionCookie did not set a session cookie")
	}
	apiReq := httptest.NewRequest(http.MethodGet, "/api/v1/spaces", nil)
	apiReq.AddCookie(cookies[0])
	apiRec := httptest.NewRecorder()
	authenticator.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(apiRec, apiReq)
	if apiRec.Code != http.StatusOK {
		t.Fatalf("Middleware rejected session cookie issued by IssueSessionCookie: status=%d", apiRec.Code)
	}

	// 5. Tamper rejection tests.
	// 5a. Tampered signature
	lb, _ := mgr.BeginLogin(ctx, store, rpID, origin)
	if _, _, err := mgr.FinishLogin(ctx, store, makeLoginReq(lb.Challenge, origin, rpID, 0x01, 3, true), rpID, origin); err == nil {
		t.Fatal("expected tampered ECDSA signature to be rejected")
	}

	// 5b. Wrong origin
	lb, _ = mgr.BeginLogin(ctx, store, rpID, origin)
	if _, _, err := mgr.FinishLogin(ctx, store, makeLoginReq(lb.Challenge, "https://evil.example.com", rpID, 0x01, 3, false), rpID, origin); err == nil {
		t.Fatal("expected wrong origin to be rejected")
	}

	// 5c. Wrong rpIdHash
	lb, _ = mgr.BeginLogin(ctx, store, rpID, origin)
	if _, _, err := mgr.FinishLogin(ctx, store, makeLoginReq(lb.Challenge, origin, "evil.example.com", 0x01, 3, false), rpID, origin); err == nil {
		t.Fatal("expected wrong rpIdHash to be rejected")
	}

	// 5d. Missing UP flag (flags = 0x00)
	lb, _ = mgr.BeginLogin(ctx, store, rpID, origin)
	if _, _, err := mgr.FinishLogin(ctx, store, makeLoginReq(lb.Challenge, origin, rpID, 0x00, 3, false), rpID, origin); err == nil {
		t.Fatal("expected missing UP flag to be rejected")
	}

	// 5e. Non-advancing signCount (2 <= 2 -> cloned/replayed authenticator!)
	lb, _ = mgr.BeginLogin(ctx, store, rpID, origin)
	if _, _, err := mgr.FinishLogin(ctx, store, makeLoginReq(lb.Challenge, origin, rpID, 0x01, 2, false), rpID, origin); err == nil {
		t.Fatal("expected non-advancing signCount to be rejected")
	}

	// 5f. Expired challenge
	now := time.Now().UTC()
	mgr.now = func() time.Time { return now }
	lb, _ = mgr.BeginLogin(ctx, store, rpID, origin)
	now = now.Add(6 * time.Minute)
	if _, _, err := mgr.FinishLogin(ctx, store, makeLoginReq(lb.Challenge, origin, rpID, 0x01, 3, false), rpID, origin); err == nil {
		t.Fatal("expected expired challenge to be rejected")
	}
}

func TestWebAuthnRS256RoundTrip(t *testing.T) {
	ctx := context.Background()
	store := openTestPasskeyStore(t)
	mgr := NewWebAuthnManager()

	const rpID = "localhost"
	const origin = "http://localhost:8080"

	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	credIDRaw := []byte("rsa-passkey-001")
	credIDB64 := base64.RawURLEncoding.EncodeToString(credIDRaw)

	regBegin, err := mgr.BeginRegister("bob", "Bob RSA", rpID, origin)
	if err != nil {
		t.Fatalf("BeginRegister: %v", err)
	}
	cdReg, _ := json.Marshal(map[string]any{
		"type":      "webauthn.create",
		"challenge": regBegin.Challenge,
		"origin":    origin,
	})
	attObj := buildAttestationObject(rpID, 0x41, 0, credIDRaw, encodeCOSERSA(&priv.PublicKey), false)
	if _, err := mgr.FinishRegister(ctx, store, RegisterFinishRequest{
		ID: credIDB64,
		Response: RegisterFinishAttestationResponse{
			ClientDataJSON:    base64.RawURLEncoding.EncodeToString(cdReg),
			AttestationObject: base64.RawURLEncoding.EncodeToString(attObj),
		},
	}, rpID, origin); err != nil {
		t.Fatalf("FinishRegister RS256: %v", err)
	}

	loginBegin, err := mgr.BeginLogin(ctx, store, rpID, origin)
	if err != nil {
		t.Fatalf("BeginLogin: %v", err)
	}
	cdLogin, _ := json.Marshal(map[string]any{
		"type":      "webauthn.get",
		"challenge": loginBegin.Challenge,
		"origin":    origin,
	})
	ad := buildAssertionAuthData(rpID, 0x01, 0) // signCount == 0 allowed when stored == 0 (synced passkeys)
	cdHash := sha256.Sum256(cdLogin)
	signed := append(append([]byte(nil), ad...), cdHash[:]...)
	digest := sha256.Sum256(signed)
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("SignPKCS1v15: %v", err)
	}

	id, _, err := mgr.FinishLogin(ctx, store, LoginFinishRequest{
		ID: credIDB64,
		Response: LoginFinishAssertionResponse{
			ClientDataJSON:    base64.RawURLEncoding.EncodeToString(cdLogin),
			AuthenticatorData: base64.RawURLEncoding.EncodeToString(ad),
			Signature:         base64.RawURLEncoding.EncodeToString(sig),
		},
	}, rpID, origin)
	if err != nil {
		t.Fatalf("FinishLogin RS256: %v", err)
	}
	if id.Subject != "bob" || id.Method != "passkey" {
		t.Fatalf("unexpected RS256 identity: %+v", id)
	}
}
