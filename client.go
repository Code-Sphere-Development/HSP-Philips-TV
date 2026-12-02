package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// JointSpace ports of the TVs: v6 (and some v5) over https with Digest
// authentication after pairing, older sets over plain http without any.
const (
	defaultHTTPSPort = 1926
	defaultHTTPPort  = 1925

	maxBody     = 4 << 20 // bytes per response
	reqTimeout  = 6 * time.Second
	probeBudget = 2500 * time.Millisecond
)

type portPair struct{ https, http int }

func (p portPair) orDefault() portPair {
	if p.https == 0 {
		p.https = defaultHTTPSPort
	}
	if p.http == 0 {
		p.http = defaultHTTPPort
	}
	return p
}

var (
	errUnauthorized = errors.New("the TV rejected the credentials")
	errCertChanged  = errors.New("the TV's certificate changed")
	errBadResponse  = errors.New("unexpected answer of the TV")
)

// statusError is an HTTP status other than 2xx and 401.
type statusError struct {
	Status int
	Path   string
}

func (e *statusError) Error() string { return fmt.Sprintf("HTTP %d for %s", e.Status, e.Path) }

// isMissing says the TV does not know the endpoint (older or other model).
func isMissing(err error) bool {
	var se *statusError
	if errors.As(err, &se) {
		return se.Status == http.StatusNotFound || se.Status == http.StatusForbidden || se.Status == http.StatusNotImplemented
	}
	return false
}

// isUnreachable says the TV did not answer at all (no route, refused, timeout).
func isUnreachable(err error) bool {
	if err == nil || errors.Is(err, errUnauthorized) || errors.Is(err, errCertChanged) || errors.Is(err, errBadResponse) {
		return false
	}
	var se *statusError
	return !errors.As(err, &se)
}

// connOpts describes how to talk to one TV.
type connOpts struct {
	host       string
	secure     bool // https with Digest, else http
	ver        int  // API version in the path (/6/…)
	ports      portPair
	user, pass string // Digest credentials of the pairing, "" for none
	pin        string // SHA-256 of the TV's certificate (hex); "" accepts any (pairing only)
	seen       *fingerprintBox
}

// fingerprintBox collects the certificate fingerprint seen on a connection.
type fingerprintBox struct {
	mu sync.Mutex
	fp string
}

func (b *fingerprintBox) set(fp string) { b.mu.Lock(); b.fp = fp; b.mu.Unlock() }
func (b *fingerprintBox) get() string   { b.mu.Lock(); defer b.mu.Unlock(); return b.fp }

// conn is a client for the JointSpace API of one TV. Credentials only ever go
// to the TV's host: redirects are never followed.
type conn struct {
	base string
	ver  int
	hc   *http.Client
}

func newConn(o connOpts) *conn {
	ports := o.ports.orDefault()
	scheme, port := "http", ports.http
	if o.secure {
		scheme, port = "https", ports.https
	}
	tr := &http.Transport{
		Proxy:               nil, // the TV is in the LAN
		DialContext:         (&net.Dialer{Timeout: 3 * time.Second, Control: onlyLocal}).DialContext,
		TLSHandshakeTimeout: 4 * time.Second,
		MaxIdleConns:        2,
		MaxIdleConnsPerHost: 2,
		IdleConnTimeout:     20 * time.Second,
		// The TVs use a self-signed certificate: it is verified by its
		// fingerprint, which is pinned at pairing (VerifyConnection below).
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true, //nolint:gosec // replaced by the fingerprint check below
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("the TV sent no certificate")
				}
				sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
				got := hex.EncodeToString(sum[:])
				if o.seen != nil {
					o.seen.set(got)
				}
				if o.pin != "" && subtle.ConstantTimeCompare([]byte(got), []byte(o.pin)) != 1 {
					return errCertChanged
				}
				return nil
			},
		},
	}
	var rt http.RoundTripper = tr
	if o.user != "" {
		rt = &digestTransport{base: tr, user: o.user, pass: o.pass}
	}
	return &conn{
		base: scheme + "://" + net.JoinHostPort(o.host, strconv.Itoa(port)),
		ver:  o.ver,
		hc: &http.Client{
			Transport:     rt,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// onlyLocal refuses to connect to addresses outside the local network, also
// when a host name resolves to one: the TV is in the LAN.
func onlyLocal(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	a, err := netip.ParseAddr(host)
	if err != nil || !(a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast()) {
		return errors.New("address is not in the local network")
	}
	return nil
}

func (c *conn) close() { c.hc.CloseIdleConnections() }

// do sends one request. out receives the JSON answer (nil: ignore the body).
func (c *conn) do(ctx context.Context, method, path string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, reqTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/"+strconv.Itoa(c.ver)+"/"+path, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		if errors.Is(err, errCertChanged) {
			return errCertChanged
		}
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return err
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return errUnauthorized
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return &statusError{Status: resp.StatusCode, Path: path}
	case len(raw) > maxBody:
		return fmt.Errorf("%w: answer too large", errBadResponse)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(bytes.TrimSpace(raw), out); err != nil {
		return fmt.Errorf("%w: not JSON", errBadResponse)
	}
	return nil
}

func (c *conn) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, nil, out)
}

func (c *conn) post(ctx context.Context, path string, body, out any) error {
	return c.do(ctx, http.MethodPost, path, body, out)
}

// --- system information -------------------------------------------------------

// authSharedKey is the key of the JointSpace pairing signature and of the
// AES-CBC encrypted fields of /system. It is the same on every TV (it ships
// in the manufacturer's apps and is widely documented), so it is no secret.
const authSharedKey = "ZmVay1EQVFOaZhwQ4Kv81ypLAZNczV9sG4KkseXWn1NEk6cXmPKO/MCa9sryslvLCFMnNe4Z4CPXzToowvhHvA=="

func sharedKey() []byte {
	k, _ := base64.StdEncoding.DecodeString(authSharedKey)
	return k
}

// cbcDecode decrypts a *_encrypted field of /system: base64 of IV (16 bytes)
// and AES-128-CBC data (PKCS#7), key = first 16 bytes of the shared key.
func cbcDecode(data string) (string, bool) {
	if data == "" {
		return "", true
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil || len(raw) < 32 || (len(raw)-16)%aes.BlockSize != 0 {
		return "", false
	}
	block, err := aes.NewCipher(sharedKey()[:16])
	if err != nil {
		return "", false
	}
	out := make([]byte, len(raw)-16)
	cipher.NewCBCDecrypter(block, raw[:16]).CryptBlocks(out, raw[16:])
	pad := int(out[len(out)-1])
	if pad < 1 || pad > aes.BlockSize || pad > len(out) {
		return "", false
	}
	for _, b := range out[len(out)-pad:] {
		if int(b) != pad {
			return "", false
		}
	}
	return string(out[:len(out)-pad]), true
}

// systemInfo is what /system tells about the TV.
type systemInfo struct {
	Name, Model, Serial, DeviceID, Software string
	API                                     int
	Featuring                               json.RawMessage
}

func parseSystem(raw []byte) (systemInfo, bool) {
	var in struct {
		Name       string              `json:"name"`
		Model      string              `json:"model"`
		ModelEnc   string              `json:"model_encrypted"`
		Serial     string              `json:"serialnumber"`
		SerialEnc  string              `json:"serialnumber_encrypted"`
		DeviceEnc  string              `json:"deviceid_encrypted"`
		Software   string              `json:"softwareversion"`
		SoftwareEn string              `json:"softwareversion_encrypted"`
		APIVersion struct{ Major int } `json:"api_version"`
		Featuring  json.RawMessage     `json:"featuring"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(raw), &in); err != nil {
		return systemInfo{}, false
	}
	pick := func(plain, enc string) string {
		if plain != "" {
			return plain
		}
		if v, ok := cbcDecode(enc); ok {
			return v
		}
		return ""
	}
	return systemInfo{
		Name: clean(in.Name, 64), Model: clean(pick(in.Model, in.ModelEnc), 64),
		Serial: pick(in.Serial, in.SerialEnc), DeviceID: pick("", in.DeviceEnc),
		Software: clean(pick(in.Software, in.SoftwareEn), 64), API: in.APIVersion.Major, Featuring: in.Featuring,
	}, true
}

// clean drops control characters and cuts s to n runes (names from the
// network end up in the UI).
func clean(s string, n int) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r < 0x20 || (r >= 0x7f && r < 0xa0) {
			continue
		}
		if len(out) >= n {
			break
		}
		out = append(out, r)
	}
	return string(out)
}

// tvID is the stable HomeSphere device ID: from the serial number, else the
// device ID of the TV, else its address.
func tvID(sys systemInfo, host string) string {
	var seed string
	switch {
	case sys.Serial != "":
		seed = "serial:" + sys.Serial
	case sys.DeviceID != "":
		seed = "device:" + sys.DeviceID
	default:
		seed = "host:" + host
	}
	sum := sha256.Sum256([]byte(seed))
	return "tv-" + hex.EncodeToString(sum[:])[:12]
}

// --- probe --------------------------------------------------------------------

// probeResult is what answers on a host.
type probeResult struct {
	Secure      bool
	Ver         int
	Sys         systemInfo
	Fingerprint string // of the TV's certificate, for the secure variant
}

var errNoTV = errors.New("no JointSpace API found")

// probeTV asks the usual endpoints of host at once and prefers https/v6, then
// the plain http variants. A 401 on https means the TV wants pairing.
func probeTV(ctx context.Context, host string, ports portPair) (probeResult, error) {
	type cand struct {
		secure bool
		ver    int
	}
	cands := []cand{{true, 6}, {false, 6}, {false, 5}, {false, 1}}
	results := make([]*probeResult, len(cands))
	var wg sync.WaitGroup
	for i, cd := range cands {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(ctx, probeBudget)
			defer cancel()
			seen := &fingerprintBox{}
			c := newConn(connOpts{host: host, secure: cd.secure, ver: cd.ver, ports: ports, seen: seen})
			defer c.close()
			var raw json.RawMessage
			err := c.get(ctx, "system", &raw)
			switch {
			case err == nil:
				sys, ok := parseSystem(raw)
				if !ok {
					return
				}
				results[i] = &probeResult{Secure: cd.secure, Ver: cd.ver, Sys: sys, Fingerprint: seen.get()}
			case errors.Is(err, errUnauthorized) && cd.secure:
				results[i] = &probeResult{Secure: true, Ver: cd.ver, Fingerprint: seen.get()}
			}
		}()
	}
	wg.Wait()
	for _, r := range results {
		if r != nil {
			return *r, nil
		}
	}
	return probeResult{}, errNoTV
}
