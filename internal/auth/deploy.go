package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
)

const DeployGitUser = "pantheon-deploy"

type DeployCredentials struct {
	key []byte
}

func NewDeployCredentials(key []byte) *DeployCredentials {
	return &DeployCredentials{key: append([]byte(nil), key...)}
}

func (d *DeployCredentials) ForSpace(spaceID string) string {
	mac := hmac.New(sha256.New, d.key)
	mac.Write([]byte(spaceID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (d *DeployCredentials) Valid(spaceID, credential string) bool {
	return d != nil && len(d.key) != 0 && hmac.Equal([]byte(d.ForSpace(spaceID)), []byte(credential))
}

func DeployGitCredential(r *http.Request) (string, bool) {
	user, pass, ok := r.BasicAuth()
	return pass, ok && user == DeployGitUser
}
