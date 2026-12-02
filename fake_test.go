package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

const (
	fakePIN     = "1234"
	fakeAuthKey = "sekrit-auth-key-xyz"
)

// fakeTV is a JointSpace v6 TV: https with Digest after pairing.
type fakeTV struct {
	mu        sync.Mutex
	t         *testing.T
	srv       *httptest.Server
	power     string
	vol       map[string]any
	ambi      string
	style     map[string]any
	channel   int
	app       map[string]any
	keys      []string
	posts     []string
	deviceID  string
	paired    bool
	androidOS bool
}

func newFakeTV(t *testing.T) *fakeTV {
	f := &fakeTV{t: t, power: "On", vol: map[string]any{"muted": false, "current": 20, "min": 0, "max": 60}, ambi: "Off",
		style: map[string]any{"styleName": "FOLLOW_VIDEO", "isExpert": false, "menuSetting": "STANDARD"}, channel: 2,
		app: map[string]any{"component": map[string]any{"packageName": playTVPackage, "className": "x.Play"}}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeTV) port() int {
	u, _ := url.Parse(f.srv.URL)
	p, _ := strconv.Atoi(u.Port())
	return p
}

func (f *fakeTV) checkDigest(w http.ResponseWriter, r *http.Request, user, pass string) bool {
	h := r.Header.Get("Authorization")
	if h != "" {
		kv := map[string]string{}
		for _, p := range strings.Split(strings.TrimPrefix(h, "Digest "), ", ") {
			k, v, _ := strings.Cut(p, "=")
			kv[k] = strings.Trim(v, `"`)
		}
		want := digestResponse(user, pass, "tv", "nonce123", kv["nc"], strings.Trim(kv["cnonce"], `"`), "auth", r.Method, r.URL.RequestURI(), "")
		if kv["username"] == user && kv["response"] == want {
			return true
		}
	}
	w.Header().Set("WWW-Authenticate", `Digest realm="tv", nonce="nonce123", qop="auth", algorithm=MD5`)
	w.WriteHeader(http.StatusUnauthorized)
	return false
}

func (f *fakeTV) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/6/")
	body, _ := io.ReadAll(r.Body)
	var in map[string]any
	_ = json.Unmarshal(body, &in)
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch path {
	case "system":
		reply(map[string]any{"name": "Wohnzimmer", "model": "55PUS8807", "serialnumber": "SER123", "softwareversion": "1.2.3",
			"api_version": map[string]any{"Major": 6}})
		return
	case "pair/request":
		f.deviceID = in["device"].(map[string]any)["id"].(string)
		reply(map[string]any{"error_id": "SUCCESS", "auth_key": fakeAuthKey, "timestamp": 12345, "timeout": 60})
		return
	case "pair/grant":
		if !f.checkDigest(w, r, f.deviceID, fakeAuthKey) {
			return
		}
		auth := in["auth"].(map[string]any)
		if auth["pin"] != fakePIN || auth["auth_signature"] != pairSignature("12345", fakePIN) {
			reply(map[string]any{"error_id": "INVALID_PIN"})
			return
		}
		f.paired = true
		reply(map[string]any{"error_id": "SUCCESS"})
		return
	}
	if !f.paired || !f.checkDigest(w, r, f.deviceID, fakeAuthKey) {
		if f.paired {
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodPost {
		f.posts = append(f.posts, path+" "+string(body))
	}
	switch {
	case path == "powerstate" && r.Method == http.MethodGet:
		reply(map[string]any{"powerstate": f.power})
	case path == "powerstate":
		f.power = in["powerstate"].(string)
	case path == "audio/volume" && r.Method == http.MethodGet:
		reply(f.vol)
	case path == "audio/volume":
		for k, v := range in {
			f.vol[k] = v
		}
	case path == "input/key":
		f.keys = append(f.keys, in["key"].(string))
	case path == "channeldb/tv":
		reply(map[string]any{"channelLists": []any{map[string]any{"id": "all"}}})
	case path == "channeldb/tv/channelLists/all":
		reply(map[string]any{"Channel": []any{
			map[string]any{"ccid": 2, "name": "ZDF", "preset": "2"}, map[string]any{"ccid": 1, "name": "Das Erste", "preset": "1"}}})
	case path == "activities/tv" && r.Method == http.MethodGet:
		reply(map[string]any{"channel": map[string]any{"ccid": f.channel, "name": map[int]string{1: "Das Erste", 2: "ZDF"}[f.channel]}})
	case path == "activities/tv":
		f.channel = int(in["channel"].(map[string]any)["ccid"].(float64))
	case path == "activities/current":
		reply(f.app)
	case path == "activities/launch":
		f.app = in["intent"].(map[string]any)
	case path == "applications":
		reply(map[string]any{"applications": []any{
			map[string]any{"label": "Netflix", "intent": map[string]any{"component": map[string]any{"packageName": "com.netflix", "className": "Main"}}},
			map[string]any{"label": "Browser", "intent": map[string]any{"component": map[string]any{"packageName": "org.web", "className": "B"}}}}})
	case path == "ambilight/power" && r.Method == http.MethodGet:
		reply(map[string]any{"power": f.ambi})
	case path == "ambilight/power":
		f.ambi = in["power"].(string)
	case path == "ambilight/supportedstyles":
		reply(map[string]any{"supportedStyles": []any{
			map[string]any{"styleName": "FOLLOW_VIDEO", "menuSettings": []string{"STANDARD", "VIVID"}},
			map[string]any{"styleName": "OFF"}, map[string]any{"styleName": "LOUNGE"}}})
	case path == "ambilight/currentconfiguration" && r.Method == http.MethodGet:
		reply(f.style)
	case path == "ambilight/currentconfiguration":
		f.style = in
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeTV) state() (power string, keys []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.power, append([]string(nil), f.keys...)
}

// --- recording sink -------------------------------------------------------------

type stateRec struct {
	avail  pluginsdk.Availability
	reason string
	json   string
}

type recSink struct {
	mu      sync.Mutex
	devices map[string]pluginsdk.Device
	states  map[string]stateRec
	removed []string
	logs    []string
}

func newRecSink() *recSink {
	return &recSink{devices: map[string]pluginsdk.Device{}, states: map[string]stateRec{}}
}

func (s *recSink) UpsertDevice(d pluginsdk.Device) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.devices[d.ExternalID] = d
	return nil
}

func (s *recSink) RemoveDevice(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removed = append(s.removed, id)
	delete(s.devices, id)
	return nil
}

func (s *recSink) StateWithReason(id string, a pluginsdk.Availability, reason string, rep any) error {
	b, _ := json.Marshal(rep)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states[id] = stateRec{a, reason, string(b)}
	return nil
}

func (s *recSink) Logf(level, format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logs = append(s.logs, level+": "+fmt.Sprintf(format, args...))
}

func (s *recSink) st(id string) stateRec {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.states[id]
}

func (s *recSink) allLogs() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.logs, "\n")
}

// newTestHandler starts a handler against the fake, with a temp data dir.
func newTestHandler(t *testing.T, f *fakeTV) (*handler, *recSink) {
	t.Helper()
	// An unused plain-http port: nothing answers there.
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	httpPort := l.Addr().(*net.TCPAddr).Port
	l.Close()
	h := &handler{dataDir: t.TempDir(), manual: true, cmdDelay: 1,
		ports: portPair{https: f.port(), http: httpPort}}
	out := newRecSink()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := h.start(ctx, out, nil); err != nil {
		t.Fatal(err)
	}
	return h, out
}

// pairFake pairs the fake through the actions and returns the TV ID.
func pairFake(t *testing.T, h *handler) string {
	t.Helper()
	ctx := context.Background()
	res, err := h.Action(ctx, "pair_start", json.RawMessage(`{"host":"127.0.0.1"}`))
	if err != nil || !strings.Contains(string(res), "pin_required") {
		t.Fatalf("pair_start: %s %v", res, err)
	}
	res, err = h.Action(ctx, "pair_confirm", json.RawMessage(`{"host":"127.0.0.1","pin":"`+fakePIN+`"}`))
	if err != nil {
		t.Fatalf("pair_confirm: %v", err)
	}
	var r struct{ ID string }
	_ = json.Unmarshal(res, &r)
	if r.ID == "" {
		t.Fatalf("no ID in %s", res)
	}
	return r.ID
}
