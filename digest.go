package main

import (
	"crypto/md5" //nolint:gosec // HTTP Digest (RFC 2617) as spoken by the TV, not a security primitive of ours
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

// digestTransport answers the TV's HTTP Digest challenge (RFC 2617 / 7616,
// MD5, qop=auth) with the credentials of the pairing. It keeps the last
// challenge and sends it ahead on the next request; a 401 with a new
// challenge (stale nonce) is answered once.
type digestTransport struct {
	base       http.RoundTripper
	user, pass string

	mu   sync.Mutex
	chal *digestChallenge
	nc   uint32
}

type digestChallenge struct{ realm, nonce, opaque, algorithm, qop string }

func md5hex(s string) string {
	sum := md5.Sum([]byte(s)) //nolint:gosec // see import
	return hex.EncodeToString(sum[:])
}

// digestResponse is the "response" value of the Authorization header.
func digestResponse(user, pass, realm, nonce, nc, cnonce, qop, method, uri, algorithm string) string {
	ha1 := md5hex(user + ":" + realm + ":" + pass)
	if strings.EqualFold(algorithm, "MD5-sess") {
		ha1 = md5hex(ha1 + ":" + nonce + ":" + cnonce)
	}
	ha2 := md5hex(method + ":" + uri)
	if qop == "" {
		return md5hex(ha1 + ":" + nonce + ":" + ha2)
	}
	return md5hex(ha1 + ":" + nonce + ":" + nc + ":" + cnonce + ":" + qop + ":" + ha2)
}

// parseChallenge reads a "Digest realm=…, nonce=…" header value.
func parseChallenge(h string) (*digestChallenge, bool) {
	h = strings.TrimSpace(h)
	if len(h) < 7 || !strings.EqualFold(h[:7], "digest ") {
		return nil, false
	}
	rest := h[7:]
	kv := map[string]string{}
	for len(rest) > 0 {
		rest = strings.TrimLeft(rest, " ,")
		eq := strings.IndexByte(rest, '=')
		if eq < 0 {
			break
		}
		key := strings.ToLower(strings.TrimSpace(rest[:eq]))
		rest = rest[eq+1:]
		var val string
		if strings.HasPrefix(rest, `"`) {
			var b strings.Builder
			i := 1
			for ; i < len(rest) && rest[i] != '"'; i++ {
				if rest[i] == '\\' && i+1 < len(rest) {
					i++
				}
				b.WriteByte(rest[i])
			}
			val = b.String()
			if i < len(rest) {
				i++
			}
			rest = rest[i:]
		} else {
			end := strings.IndexByte(rest, ',')
			if end < 0 {
				end = len(rest)
			}
			val = strings.TrimSpace(rest[:end])
			rest = rest[end:]
		}
		kv[key] = val
	}
	c := &digestChallenge{realm: kv["realm"], nonce: kv["nonce"], opaque: kv["opaque"], algorithm: kv["algorithm"]}
	if c.nonce == "" {
		return nil, false
	}
	if alg := strings.ToUpper(c.algorithm); alg != "" && alg != "MD5" && alg != "MD5-SESS" {
		return nil, false
	}
	for _, q := range strings.Split(kv["qop"], ",") {
		if strings.TrimSpace(q) == "auth" {
			c.qop = "auth"
		}
	}
	return c, true
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\r", "", "\n", "").Replace(s) + `"`
}

func (t *digestTransport) authorize(req *http.Request, c *digestChallenge) {
	t.mu.Lock()
	t.nc++
	nc := fmt.Sprintf("%08x", t.nc)
	t.mu.Unlock()
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	cnonce := hex.EncodeToString(rnd[:])
	uri := req.URL.RequestURI()
	resp := digestResponse(t.user, t.pass, c.realm, c.nonce, nc, cnonce, c.qop, req.Method, uri, c.algorithm)
	var b strings.Builder
	b.WriteString("Digest username=" + quote(t.user) + ", realm=" + quote(c.realm) + ", nonce=" + quote(c.nonce) +
		", uri=" + quote(uri) + ", response=" + quote(resp))
	if c.algorithm != "" {
		b.WriteString(", algorithm=" + c.algorithm)
	}
	if c.opaque != "" {
		b.WriteString(", opaque=" + quote(c.opaque))
	}
	if c.qop != "" {
		b.WriteString(", qop=" + c.qop + ", nc=" + nc + ", cnonce=" + quote(cnonce))
	}
	req.Header.Set("Authorization", b.String())
}

// RoundTrip implements http.RoundTripper.
func (t *digestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	first := req.Clone(req.Context())
	t.mu.Lock()
	known := t.chal
	t.mu.Unlock()
	if known != nil {
		t.authorize(first, known)
	}
	resp, err := t.base.RoundTrip(first)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	var chal *digestChallenge
	for _, h := range resp.Header.Values("WWW-Authenticate") {
		if c, ok := parseChallenge(h); ok {
			chal = c
			break
		}
	}
	if chal == nil {
		return resp, nil
	}
	retry := req.Clone(req.Context())
	if req.Body != nil && req.Body != http.NoBody {
		if req.GetBody == nil {
			return resp, nil
		}
		body, err := req.GetBody()
		if err != nil {
			return resp, nil
		}
		retry.Body = body
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	t.mu.Lock()
	t.chal = chal
	t.mu.Unlock()
	t.authorize(retry, chal)
	return t.base.RoundTrip(retry)
}
