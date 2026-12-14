package notify

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// PushSubscription represents one browser/iOS PWA Web Push endpoint and encryption keys.
type PushSubscription struct {
	ID        string    `json:"id"`
	Endpoint  string    `json:"endpoint"`
	P256DH    string    `json:"p256dh"`
	Auth      string    `json:"auth"`
	UserAgent string    `json:"user_agent,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// PushSubscriptionStore supplies active Web Push subscriptions and deletes expired (404/410) endpoints.
type PushSubscriptionStore interface {
	ListPushSubscriptions(ctx context.Context) ([]PushSubscription, error)
	DeletePushSubscription(ctx context.Context, endpoint string) error
}

// VAPIDKeys holds a P-256 VAPID keypair encoded in unpadded base64url (RFC 8292).
type VAPIDKeys struct {
	PublicKey  string `json:"public_key"`
	PrivateKey string `json:"private_key"`
	Subject    string `json:"subject"`
}

// GenerateVAPIDKeys creates a fresh P-256 keypair suitable for iOS/Safari/Chrome/Firefox Web Push.
func GenerateVAPIDKeys(subject string) (VAPIDKeys, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return VAPIDKeys{}, fmt.Errorf("generate P-256 key: %w", err)
	}
	pubBytes := make([]byte, 65)
	pubBytes[0] = 0x04
	priv.PublicKey.X.FillBytes(pubBytes[1:33])
	priv.PublicKey.Y.FillBytes(pubBytes[33:65])

	privBytes := make([]byte, 32)
	priv.D.FillBytes(privBytes)

	if strings.TrimSpace(subject) == "" {
		subject = "mailto:pantheon@localhost"
	}
	return VAPIDKeys{
		PublicKey:  base64.RawURLEncoding.EncodeToString(pubBytes),
		PrivateKey: base64.RawURLEncoding.EncodeToString(privBytes),
		Subject:    subject,
	}, nil
}

// WebPushNotifier sends RFC 8291 (aes128gcm) + RFC 8292 (VAPID ES256) notifications to all stored PWA subscribers.
type WebPushNotifier struct {
	Keys       VAPIDKeys
	Store      PushSubscriptionStore
	HTTPClient *http.Client
}

// NewWebPushNotifier constructs a pure-Go Web Push notifier.
func NewWebPushNotifier(keys VAPIDKeys, store PushSubscriptionStore) *WebPushNotifier {
	return &WebPushNotifier{
		Keys:       keys,
		Store:      store,
		HTTPClient: &http.Client{Timeout: 10 * time.Second},
	}
}

// Notify encrypts and pushes a concise JSON alert to every registered Web Push subscription.
func (w *WebPushNotifier) Notify(ctx context.Context, title, message, linkURL string) error {
	if w == nil || w.Store == nil || w.Keys.PublicKey == "" || w.Keys.PrivateKey == "" {
		return nil
	}
	subs, err := w.Store.ListPushSubscriptions(ctx)
	if err != nil || len(subs) == 0 {
		return err
	}
	payload, _ := json.Marshal(map[string]string{
		"title": title,
		"body":  message,
		"url":   linkURL,
	})
	var errs []string
	for _, sub := range subs {
		status, sendErr := w.SendOne(ctx, sub, payload)
		if status == http.StatusNotFound || status == http.StatusGone {
			_ = w.Store.DeletePushSubscription(ctx, sub.Endpoint)
			continue
		}
		if sendErr != nil {
			errs = append(errs, sendErr.Error())
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// SendOne delivers one RFC 8291 aes128gcm encrypted payload with a VAPID ES256 Authorization header.
func (w *WebPushNotifier) SendOne(ctx context.Context, sub PushSubscription, plaintext []byte) (int, error) {
	body, err := EncryptRFC8291(sub.P256DH, sub.Auth, plaintext)
	if err != nil {
		return 0, fmt.Errorf("encrypt webpush payload: %w", err)
	}
	authHeader, err := BuildVAPIDAuthHeader(sub.Endpoint, w.Keys.Subject, w.Keys.PublicKey, w.Keys.PrivateKey, time.Now().UTC().Add(12*time.Hour))
	if err != nil {
		return 0, fmt.Errorf("build vapid header: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("TTL", "86400")
	req.Header.Set("Urgency", "high")
	req.Header.Set("Authorization", authHeader)

	client := w.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return resp.StatusCode, fmt.Errorf("webpush endpoint returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return resp.StatusCode, nil
}

// BuildVAPIDAuthHeader builds a RFC 8292 `vapid t=<jwt>, k=<pub>` Authorization header.
func BuildVAPIDAuthHeader(endpoint, subject, pubB64, privB64 string, exp time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid push endpoint %q", endpoint)
	}
	aud := u.Scheme + "://" + u.Host
	if strings.TrimSpace(subject) == "" {
		subject = "mailto:pantheon@localhost"
	}

	privRaw, err := decodeBase64Flexible(privB64)
	if err != nil || len(privRaw) != 32 {
		return "", fmt.Errorf("invalid VAPID private key")
	}
	pubRaw, err := decodeBase64Flexible(pubB64)
	if err != nil || len(pubRaw) != 65 || pubRaw[0] != 0x04 {
		return "", fmt.Errorf("invalid VAPID public key")
	}

	d := new(big.Int).SetBytes(privRaw)
	priv := &ecdsa.PrivateKey{
		PublicKey: ecdsa.PublicKey{
			Curve: elliptic.P256(),
			X:     new(big.Int).SetBytes(pubRaw[1:33]),
			Y:     new(big.Int).SetBytes(pubRaw[33:65]),
		},
		D: d,
	}

	headerJSON := `{"typ":"JWT","alg":"ES256"}`
	claimsJSON, _ := json.Marshal(map[string]any{
		"aud": aud,
		"exp": exp.Unix(),
		"sub": subject,
	})
	signingInput := base64.RawURLEncoding.EncodeToString([]byte(headerJSON)) + "." + base64.RawURLEncoding.EncodeToString(claimsJSON)
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign vapid jwt: %w", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	jwt := signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
	return fmt.Sprintf("vapid t=%s, k=%s", jwt, base64.RawURLEncoding.EncodeToString(pubRaw)), nil
}

// EncryptRFC8291 encrypts plaintext into the RFC 8291 / RFC 8188 aes128gcm wire format.
func EncryptRFC8291(p256dhB64, authB64 string, plaintext []byte) ([]byte, error) {
	uaPubBytes, err := decodeBase64Flexible(p256dhB64)
	if err != nil || len(uaPubBytes) != 65 || uaPubBytes[0] != 0x04 {
		return nil, fmt.Errorf("invalid p256dh key")
	}
	authSecret, err := decodeBase64Flexible(authB64)
	if err != nil || len(authSecret) != 16 {
		return nil, fmt.Errorf("invalid auth secret")
	}

	curve := ecdh.P256()
	uaPub, err := curve.NewPublicKey(uaPubBytes)
	if err != nil {
		return nil, fmt.Errorf("parse user-agent public key: %w", err)
	}
	asPriv, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate ephemeral key: %w", err)
	}
	asPubBytes := asPriv.PublicKey().Bytes()
	sharedSecret, err := asPriv.ECDH(uaPub)
	if err != nil {
		return nil, fmt.Errorf("ecdh exchange: %w", err)
	}

	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, fmt.Errorf("generate salt: %w", err)
	}

	// RFC 8291 Section 3.3: IKM = HKDF(salt=auth_secret, ikm=ecdh_secret, info="WebPush: info\x00" || ua_public || as_public, L=32)
	prkKey := hkdfExtract(authSecret, sharedSecret)
	keyInfo := make([]byte, 0, len("WebPush: info\x00")+len(uaPubBytes)+len(asPubBytes))
	keyInfo = append(keyInfo, []byte("WebPush: info\x00")...)
	keyInfo = append(keyInfo, uaPubBytes...)
	keyInfo = append(keyInfo, asPubBytes...)
	ikm := hkdfExpand(prkKey, keyInfo, 32)

	// RFC 8188 Section 2.2/2.3: CEK (16 bytes) and Nonce (12 bytes)
	prk := hkdfExtract(salt, ikm)
	cek := hkdfExpand(prk, []byte("Content-Encoding: aes128gcm\x00"), 16)
	nonce := hkdfExpand(prk, []byte("Content-Encoding: nonce\x00"), 12)

	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	// Final record delimiter 0x02 per RFC 8188.
	padded := make([]byte, len(plaintext)+1)
	copy(padded, plaintext)
	padded[len(plaintext)] = 0x02
	ciphertext := gcm.Seal(nil, nonce, padded, nil)

	// RFC 8188 header: salt(16) || rs(4, big-endian 4096) || idlen(1, 65) || keyid(asPubBytes, 65)
	var out bytes.Buffer
	out.Write(salt)
	var rs [4]byte
	binary.BigEndian.PutUint32(rs[:], 4096)
	out.Write(rs[:])
	out.WriteByte(byte(len(asPubBytes)))
	out.Write(asPubBytes)
	out.Write(ciphertext)
	return out.Bytes(), nil
}

// MultiNotifier fans out notifications to all configured non-nil Notifier backends (Pushover + Web Push).
type MultiNotifier struct {
	Backends []Notifier
}

func NewMultiNotifier(backends ...Notifier) *MultiNotifier {
	var active []Notifier
	for _, b := range backends {
		if b != nil {
			active = append(active, b)
		}
	}
	return &MultiNotifier{Backends: active}
}

func (m *MultiNotifier) Notify(ctx context.Context, title, message, linkURL string) error {
	if m == nil || len(m.Backends) == 0 {
		return nil
	}
	var errs []string
	for _, b := range m.Backends {
		if err := b.Notify(ctx, title, message, linkURL); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, " | "))
	}
	return nil
}

func hkdfExtract(salt, ikm []byte) []byte {
	mac := hmac.New(sha256.New, salt)
	mac.Write(ikm)
	return mac.Sum(nil)
}

func hkdfExpand(prk, info []byte, length int) []byte {
	mac := hmac.New(sha256.New, prk)
	mac.Write(info)
	mac.Write([]byte{0x01})
	sum := mac.Sum(nil)
	return sum[:length]
}

func decodeBase64Flexible(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.URLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.StdEncoding.DecodeString(s)
}
