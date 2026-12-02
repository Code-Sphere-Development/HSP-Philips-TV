package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // the TV's pairing signature is HMAC-SHA1
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// The pairing of the JointSpace API v6: /pair/request makes the TV show a
// PIN and returns an auth key and a timestamp; /pair/grant sends the PIN with
// an HMAC-SHA1 signature over timestamp+PIN (key: the shared key), signed in
// Digest authentication with the device ID and the auth key. Afterwards the
// device ID is the user name and the auth key the password of every request.

const (
	pairAppID   = "homesphere"
	pairAppName = "HomeSphere"
	pairTimeout = 60 // seconds the PIN is valid when the TV does not say
	maxPending  = 16
)

var (
	errWrongPIN   = errors.New("wrong or expired PIN")
	errPairFailed = errors.New("the TV refused the pairing")
)

// pairState is a pairing started with /pair/request, waiting for the PIN.
type pairState struct {
	DeviceID  string
	AuthKey   string // never logged or returned
	Timestamp string
	Expires   time.Time
	Probe     probeResult
	Name      string
}

type pairDevice struct {
	DeviceName string `json:"device_name"`
	DeviceOS   string `json:"device_os"`
	Type       string `json:"type"`
	ID         string `json:"id"`
	AppID      string `json:"app_id"`
	AppName    string `json:"app_name"`
}

func newPairDevice(id string) pairDevice {
	return pairDevice{DeviceName: pairAppName, DeviceOS: "Android", Type: "native", ID: id, AppID: pairAppID, AppName: pairAppName}
}

// pairSignature is auth_signature: base64(HMAC-SHA1(sharedKey, timestamp+pin)).
func pairSignature(timestamp, pin string) string {
	m := hmac.New(sha1.New, sharedKey())
	m.Write([]byte(timestamp))
	m.Write([]byte(pin))
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// pairRequest starts the pairing on the TV; the TV shows the PIN.
func pairRequest(ctx context.Context, host string, ports portPair, pr probeResult) (*pairState, error) {
	c := newConn(connOpts{host: host, secure: true, ver: pr.Ver, ports: ports, seen: &fingerprintBox{}})
	defer c.close()
	id := randomHex(16)
	access := map[string]any{"scope": []string{"read", "write", "control"}}
	if len(pr.Sys.Featuring) > 0 && string(pr.Sys.Featuring) != "null" {
		access["featuring"] = pr.Sys.Featuring
	}
	var resp struct {
		ErrorID   string      `json:"error_id"`
		AuthKey   string      `json:"auth_key"`
		Timestamp json.Number `json:"timestamp"`
		Timeout   int         `json:"timeout"`
	}
	if err := c.post(ctx, "pair/request", map[string]any{"access": access, "device": newPairDevice(id)}, &resp); err != nil {
		return nil, err
	}
	if resp.ErrorID != "SUCCESS" || resp.AuthKey == "" || resp.Timestamp == "" {
		return nil, errPairFailed
	}
	timeout := resp.Timeout
	if timeout <= 0 || timeout > 300 {
		timeout = pairTimeout
	}
	return &pairState{DeviceID: id, AuthKey: resp.AuthKey, Timestamp: resp.Timestamp.String(),
		Expires: time.Now().Add(time.Duration(timeout) * time.Second), Probe: pr}, nil
}

// pairGrant finishes the pairing with the PIN and returns the fingerprint to
// pin. The PIN is used here only.
func pairGrant(ctx context.Context, host string, ports portPair, st *pairState, pin string) error {
	seen := &fingerprintBox{}
	c := newConn(connOpts{host: host, secure: true, ver: st.Probe.Ver, ports: ports, user: st.DeviceID, pass: st.AuthKey, seen: seen})
	defer c.close()
	body := map[string]any{
		"auth": map[string]any{
			"auth_appId": "1", "auth_timestamp": json.Number(st.Timestamp), "auth_signature": pairSignature(st.Timestamp, pin), "pin": pin,
		},
		"device": newPairDevice(st.DeviceID),
	}
	var resp struct {
		ErrorID string `json:"error_id"`
	}
	err := c.post(ctx, "pair/grant", body, &resp)
	switch {
	case errors.Is(err, errUnauthorized):
		return errWrongPIN
	case err != nil:
		if isUnreachable(err) {
			return err
		}
		return errWrongPIN
	case resp.ErrorID != "SUCCESS":
		return errWrongPIN
	}
	if got := seen.get(); got != "" && st.Probe.Fingerprint != "" && got != st.Probe.Fingerprint {
		return errCertChanged // a different device answered than the one that showed the PIN
	}
	return nil
}

// validPIN accepts the digits the TV shows (4, in theory up to 8).
func validPIN(pin string) bool {
	if len(pin) < 4 || len(pin) > 8 {
		return false
	}
	for _, r := range pin {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
