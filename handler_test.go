package main

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

func TestDigestRFCVector(t *testing.T) {
	// RFC 2617 section 3.5.
	got := digestResponse("Mufasa", "Circle Of Life", "testrealm@host.com", "dcd98b7102dd2f0e8b11d0f600bfb0c093",
		"00000001", "0a4f113b", "auth", "GET", "/dir/index.html", "")
	if got != "6629fae49393a05397450978507c4ef1" {
		t.Errorf("response = %s", got)
	}
	_ = md5.Sum
	_ = hex.EncodeToString
}

func TestParseChallenge(t *testing.T) {
	c, ok := parseChallenge(`Digest realm="a, b", nonce="n1", qop="auth,auth-int", opaque="o"`)
	if !ok || c.realm != "a, b" || c.nonce != "n1" || c.qop != "auth" || c.opaque != "o" {
		t.Errorf("%+v %v", c, ok)
	}
	for _, bad := range []string{"Basic realm=x", `Digest realm="x"`, `Digest nonce="x", algorithm=SHA-256`} {
		if _, ok := parseChallenge(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestPairSignature(t *testing.T) {
	if pairSignature("1", "2") == pairSignature("1", "3") || len(pairSignature("1", "2")) != 28 {
		t.Error("signature does not depend on the PIN or has the wrong length")
	}
}

func TestCbcDecodeRejectsGarbage(t *testing.T) {
	for _, s := range []string{"!!", "AAAA", ""} {
		if v, ok := cbcDecode(s); s != "" && ok {
			t.Errorf("%q decoded to %q", s, v)
		}
	}
}

func TestPairingFlowAndPersistence(t *testing.T) {
	f := newFakeTV(t)
	h, out := newTestHandler(t, f)
	id := pairFake(t, h)
	if !strings.HasPrefix(id, "tv-") {
		t.Fatal(id)
	}
	// Stored with 0600, credentials only there.
	p := filepath.Join(h.dataDir, storeFile)
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("store: %v %v", fi, err)
	}
	raw, _ := os.ReadFile(p)
	if !strings.Contains(string(raw), fakeAuthKey) || !strings.Contains(string(raw), `"fingerprint"`) {
		t.Error("credentials or fingerprint not stored")
	}
	h.pollAll(context.Background())
	if d := out.devices[id]; d.Name != "Wohnzimmer" || d.Model != "55PUS8807" {
		t.Errorf("device %+v", d)
	}
	// Restart: the TV comes back from disk.
	h2 := &handler{dataDir: h.dataDir, manual: true, ports: h.ports}
	out2 := newRecSink()
	if err := h2.start(context.Background(), out2, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := out2.devices[id]; !ok {
		t.Fatal("TV not restored")
	}
	if s := out2.st(id + "/player"); s.avail != pluginsdk.Unavailable {
		t.Errorf("before the first poll: %+v", s)
	}
	h2.pollAll(context.Background())
	if s := out2.st(id + "/player"); s.avail != pluginsdk.Available || s.json != `{"media_title":"ZDF","muted":false,"on":true,"volume":33}` {
		t.Errorf("player %+v", s)
	}
}

func TestWrongPINAndExpired(t *testing.T) {
	f := newFakeTV(t)
	h, _ := newTestHandler(t, f)
	ctx := context.Background()
	if _, err := h.Action(ctx, "pair_start", json.RawMessage(`{"host":"127.0.0.1"}`)); err != nil {
		t.Fatal(err)
	}
	_, err := h.Action(ctx, "pair_confirm", json.RawMessage(`{"host":"127.0.0.1","pin":"9999"}`))
	if code := codeOf(err); code != "wrong_pin" {
		t.Errorf("code %q (%v)", code, err)
	}
	// The PIN is spent: a second try needs a new pairing.
	_, err = h.Action(ctx, "pair_confirm", json.RawMessage(`{"host":"127.0.0.1","pin":"1234"}`))
	if code := codeOf(err); code != "pair_expired" {
		t.Errorf("code %q", code)
	}
	_, err = h.Action(ctx, "pair_confirm", json.RawMessage(`{"host":"127.0.0.1","pin":"12a"}`))
	if code := codeOf(err); code != "invalid_pin" {
		t.Errorf("code %q", code)
	}
	if len(h.tvs) != 0 {
		t.Error("a TV was added")
	}
}

func codeOf(err error) string {
	var e *pluginsdk.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func TestInvalidHosts(t *testing.T) {
	h, _ := newTestHandler(t, newFakeTV(t))
	for _, host := range []string{"", "8.8.8.8", "http://192.168.1.2", "192.168.1.2:1926", "a/b", "ex ample"} {
		b, _ := json.Marshal(map[string]string{"host": host})
		if _, err := h.Action(context.Background(), "pair_start", b); codeOf(err) != "invalid_host" {
			t.Errorf("%q: %v", host, err)
		}
	}
	for _, ok := range []string{"192.168.1.2", "10.0.0.1", "127.0.0.1", "fe80::1", "tv.local"} {
		if err := validHost(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}

func TestUnreachableHost(t *testing.T) {
	f := newFakeTV(t)
	h, _ := newTestHandler(t, f)
	_, err := h.Action(context.Background(), "pair_start", json.RawMessage(`{"host":"127.0.0.2"}`))
	if codeOf(err) != "unreachable" {
		t.Errorf("%v", err)
	}
}

func TestStatesAndMappings(t *testing.T) {
	f := newFakeTV(t)
	h, out := newTestHandler(t, f)
	id := pairFake(t, h)
	h.pollAll(context.Background())
	want := map[string]string{
		"/player":          `{"media_title":"ZDF","muted":false,"on":true,"volume":33}`,
		"/ambilight":       `{"on":false}`,
		"/ambilight_style": `{"option":"FOLLOW_VIDEO/STANDARD"}`,
		"/online":          `{"on":true}`,
		"/model":           `{"value":"55PUS8807"}`,
		"/api":             `{"value":6}`,
	}
	for k, v := range want {
		if s := out.st(id + k); s.avail != pluginsdk.Available || s.json != v {
			t.Errorf("%s = %+v, want %s", k, s, v)
		}
	}
	d := out.devices[id]
	caps := map[string]pluginsdk.Capability{}
	for _, c := range d.Capabilities {
		caps[c.Key] = c
	}
	for _, k := range []string{"player", "ambilight", "ambilight_style", "model"} {
		if _, ok := caps[k]; !ok {
			t.Errorf("capability %s missing", k)
		}
	}
	for _, k := range []string{"source", "channel", "app", "mute", "nowplaying", "key_home"} {
		if _, ok := caps[k]; ok {
			t.Errorf("capability %s should be gone", k)
		}
	}
	if caps["player"].Type != pluginsdk.TypeMediaPlayer || !caps["model"].Diagnostic {
		t.Error("types")
	}
	pa := caps["player"].Attributes
	if got := strings.Join(pa["supported_commands"].([]string), ","); got != "mute,play_media,send_key" {
		t.Errorf("supported_commands %s", got)
	}
	if _, ok := pa["source_list"]; ok {
		t.Error("source_list without old API")
	}
	ml := pa["media_list"].([]mediaEntry)
	if len(ml) != 4 || ml[0] != (mediaEntry{"1", "Das Erste", "channel"}) || ml[1].ID != "2" || ml[2].Kind != "app" || ml[2].ID != "org.web/B" {
		t.Errorf("media_list %v", ml)
	}
	keys := pa["keys"].([]string)
	if keys[0] != "home" || len(keys) != len(remoteKeys) {
		t.Errorf("keys %v", keys)
	}
	styles := caps["ambilight_style"].Attributes["options"].([]string)
	if len(styles) != 3 || styles[0] != "FOLLOW_VIDEO/STANDARD" || styles[2] != "LOUNGE" {
		t.Errorf("styles %v", styles)
	}
	// Features persisted for the next start.
	raw, _ := os.ReadFile(filepath.Join(h.dataDir, storeFile))
	if !strings.Contains(string(raw), `"ambilight": true`) || !strings.Contains(string(raw), `"channels": true`) {
		t.Errorf("features not stored: %s", raw)
	}
}

func TestCommands(t *testing.T) {
	f := newFakeTV(t)
	h, out := newTestHandler(t, f)
	id := pairFake(t, h)
	ctx := context.Background()
	h.pollAll(ctx)
	do := func(key, cmd string, args map[string]any) error { return h.Command(ctx, id+"/"+key, cmd, args) }

	if err := do("player", "set_volume", map[string]any{"value": 50.0}); err != nil {
		t.Fatal(err)
	}
	if f.vol["current"].(float64) != 30 {
		t.Errorf("volume %v", f.vol)
	}
	if s := out.st(id + "/player"); s.json != `{"media_title":"ZDF","muted":false,"on":true,"volume":50}` {
		t.Errorf("state not refreshed: %+v", s)
	}
	if err := do("player", "set_volume", map[string]any{"value": 101.0}); codeOf(err) != "invalid_args" {
		t.Errorf("%v", err)
	}
	if err := do("player", "mute", map[string]any{"muted": true}); err != nil || f.vol["muted"] != true {
		t.Errorf("%v %v", err, f.vol)
	}
	if s := out.st(id + "/player"); s.json != `{"media_title":"ZDF","muted":true,"on":true,"volume":50}` {
		t.Errorf("muted not reported: %+v", s)
	}
	if err := do("player", "mute", map[string]any{"muted": false}); err != nil || f.vol["muted"] != false {
		t.Errorf("%v %v", err, f.vol)
	}
	if err := do("player", "mute", map[string]any{"muted": "yes"}); codeOf(err) != "invalid_args" {
		t.Errorf("%v", err)
	}
	if err := do("player", "turn_off", nil); err != nil {
		t.Fatal(err)
	}
	if p, _ := f.state(); p != "Standby" {
		t.Error("not in standby")
	}
	if s := out.st(id + "/player"); s.json != `{"on":false}` {
		t.Errorf("%+v", s)
	}
	if err := do("player", "turn_on", nil); err != nil {
		t.Fatal(err)
	}
	if err := do("player", "play_media", map[string]any{"id": "1", "kind": "channel"}); err != nil || f.channel != 1 {
		t.Errorf("%v %d", err, f.channel)
	}
	if err := do("player", "play_media", map[string]any{"id": "2"}); err != nil || f.channel != 2 {
		t.Errorf("%v %d", err, f.channel)
	}
	if err := do("player", "play_media", map[string]any{"id": "99"}); codeOf(err) != "invalid_args" {
		t.Errorf("%v", err)
	}
	if err := do("player", "play_media", map[string]any{"id": "1", "kind": "app"}); codeOf(err) != "invalid_args" {
		t.Errorf("kind not respected: %v", err)
	}
	if err := do("player", "play_media", map[string]any{"id": "com.netflix/Main", "kind": "app"}); err != nil {
		t.Fatal(err)
	}
	if s := out.st(id + "/player"); !strings.Contains(s.json, `"media_title":"Netflix"`) {
		t.Errorf("%+v", s)
	}
	if err := do("ambilight", "turn_on", nil); err != nil || f.ambi != "On" {
		t.Errorf("%v %s", err, f.ambi)
	}
	if err := do("ambilight_style", "select_option", map[string]any{"option": "FOLLOW_VIDEO/VIVID"}); err != nil || f.style["menuSetting"] != "VIVID" {
		t.Errorf("%v %v", err, f.style)
	}
	for _, k := range []string{"home", "channel_down"} {
		if err := do("player", "send_key", map[string]any{"key": k}); err != nil {
			t.Fatal(err)
		}
	}
	if _, keys := f.state(); strings.Join(keys, ",") != "Home,ChannelStepDown" {
		t.Errorf("keys %v", keys)
	}
	if err := do("player", "send_key", map[string]any{"key": "format"}); codeOf(err) != "invalid_args" {
		t.Errorf("%v", err)
	}
	if err := do("player", "select_source", map[string]any{"source": "HDMI 1"}); codeOf(err) != "invalid_args" {
		t.Errorf("select_source without sources: %v", err)
	}
	if err := h.Command(ctx, "tv-unknown/player", "play", nil); codeOf(err) != "invalid_args" {
		t.Errorf("%v", err)
	}
}

func TestOfflineAndRecovery(t *testing.T) {
	f := newFakeTV(t)
	h, out := newTestHandler(t, f)
	id := pairFake(t, h)
	ctx := context.Background()
	h.pollAll(ctx)
	f.srv.Close()
	h.pollAll(ctx)
	h.pollAll(ctx)
	if s := out.st(id + "/player"); s.avail != pluginsdk.Unavailable || s.reason != pluginsdk.ReasonNoResponse || s.json != "null" {
		t.Errorf("player %+v", s)
	}
	if s := out.st(id + "/online"); s.json != `{"on":false}` || s.avail != pluginsdk.Available {
		t.Errorf("online %+v", s)
	}
	if err := h.Command(ctx, id+"/player", "send_key", map[string]any{"key": "home"}); !errors.Is(err, pluginsdk.ErrUnavailable) && codeOf(err) != "unavailable" {
		t.Errorf("%v", err)
	}
	n := 0
	for _, l := range out.logs {
		if strings.Contains(l, "does not answer") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d log lines for the outage, want one:\n%s", n, out.allLogs())
	}
}

func TestExpiredCredentialsAndCertChange(t *testing.T) {
	f := newFakeTV(t)
	h, out := newTestHandler(t, f)
	id := pairFake(t, h)
	ctx := context.Background()
	f.mu.Lock()
	f.deviceID = "someone-else" // the TV forgot the pairing
	f.mu.Unlock()
	h.pollAll(ctx)
	s := out.st(id + "/player")
	if s.avail != pluginsdk.Unavailable || s.reason != text("de", "reason_unauthorized") {
		t.Errorf("%+v", s)
	}
	// Another certificate: the pin refuses it.
	h.mu.Lock()
	h.tvs[id].c.close()
	h.tvs[id] = h.newRT(func() storedTV { r := h.tvs[id].rec; r.Fingerprint = strings.Repeat("0", 64); return r }())
	h.mu.Unlock()
	h.pollAll(ctx)
	if s := out.st(id + "/player"); s.reason != text("de", "reason_cert") {
		t.Errorf("%+v", s)
	}
}

func TestSecretsNeverLeak(t *testing.T) {
	f := newFakeTV(t)
	h, out := newTestHandler(t, f)
	id := pairFake(t, h)
	ctx := context.Background()
	h.pollAll(ctx)
	_ = h.Command(ctx, id+"/player", "turn_off", nil)
	var all strings.Builder
	all.WriteString(out.allLogs())
	for _, a := range []string{"list", "discover"} {
		b, err := h.Action(ctx, a, nil)
		if err != nil {
			t.Fatal(err)
		}
		all.Write(b)
	}
	b, _ := h.Action(ctx, "pair_start", json.RawMessage(`{"host":"127.0.0.1"}`))
	all.Write(b)
	b, _ = h.Action(ctx, "pair_confirm", json.RawMessage(`{"host":"127.0.0.1","pin":"1234"}`))
	all.Write(b)
	_, err := h.Action(ctx, "pair_confirm", json.RawMessage(`{"host":"127.0.0.1","pin":"7777"}`))
	all.WriteString(err.Error())
	for _, s := range out.states {
		all.WriteString(s.json + s.reason)
	}
	d, _ := json.Marshal(out.devices)
	all.Write(d)
	for _, secret := range []string{fakeAuthKey, "7777", fakePIN + `"}`} {
		if strings.Contains(all.String(), secret) {
			t.Errorf("secret %q found in logs, results, states or devices", secret)
		}
	}
	if strings.Contains(all.String(), h.tvs[id].rec.User) {
		t.Error("device ID of the pairing leaked")
	}
}

func TestRemove(t *testing.T) {
	f := newFakeTV(t)
	h, out := newTestHandler(t, f)
	id := pairFake(t, h)
	ctx := context.Background()
	if _, err := h.Action(ctx, "remove", json.RawMessage(`{"id":"tv-nope"}`)); codeOf(err) != "not_found" {
		t.Errorf("%v", err)
	}
	if _, err := h.Action(ctx, "remove", json.RawMessage(`{"id":"`+id+`"}`)); err != nil {
		t.Fatal(err)
	}
	if len(out.removed) != 1 || out.removed[0] != id {
		t.Errorf("removed %v", out.removed)
	}
	recs, _, _ := store{h.dataDir}.load()
	if len(recs) != 0 {
		t.Errorf("%v", recs)
	}
}

func TestListSortedByName(t *testing.T) {
	h, _ := newTestHandler(t, newFakeTV(t))
	h.mu.Lock()
	for _, n := range []string{"Zimmer", "bad", "Küche"} {
		id := "tv-" + n
		h.tvs[id] = &tvRT{rec: storedTV{ID: id, Name: n}, c: newConn(connOpts{host: "127.0.0.1"}), sent: map[string]string{}}
	}
	h.mu.Unlock()
	b, _ := h.Action(context.Background(), "list", nil)
	var r struct{ TVs []tvInfo }
	_ = json.Unmarshal(b, &r)
	if len(r.TVs) != 3 || r.TVs[0].Name != "bad" || r.TVs[1].Name != "Küche" || r.TVs[2].Name != "Zimmer" {
		t.Errorf("%+v", r.TVs)
	}
}

func TestStoreSkipsInvalidAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := store{dir}
	good := storedTV{ID: "tv-abc", Name: "B", Host: "192.168.1.5", Secure: true, Ver: 6, User: "u", AuthKey: "k"}
	if err := s.save([]storedTV{good, {ID: "tv-aaa", Name: "A", Host: "192.168.1.6", Ver: 1}}); err != nil {
		t.Fatal(err)
	}
	got, skipped, err := s.load()
	if err != nil || len(skipped) != 0 || len(got) != 2 || got[0].Name != "A" || got[1] != good {
		t.Fatalf("%+v %v %v", got, skipped, err)
	}
	raw := `{"tvs":[{"id":"x","host":"1.1.1.1","ver":6},{"id":"tv-1","host":"192.168.1.5","ver":6,"secure":true},{"id":"tv-2","host":"192.168.1.5","ver":1},{"id":"tv-2","host":"192.168.1.5","ver":1}]}`
	_ = os.WriteFile(filepath.Join(dir, storeFile), []byte(raw), 0o600)
	got, skipped, _ = s.load()
	if len(got) != 1 || len(skipped) != 3 {
		t.Errorf("%+v %v", got, skipped)
	}
	_ = os.WriteFile(filepath.Join(dir, storeFile), []byte("{"), 0o600)
	if _, _, err := s.load(); err == nil {
		t.Error("broken JSON accepted")
	}
	if err := (store{}).save(nil); err == nil {
		t.Error("save without directory")
	}
}

func TestConfig(t *testing.T) {
	for in, want := range map[string]int{``: 10, `{}`: 10, `{"poll_seconds":3}`: 3, `{"poll_seconds":300}`: 300} {
		c, err := parseConfig(json.RawMessage(in))
		if err != nil || c.PollSeconds != want {
			t.Errorf("%q: %+v %v", in, c, err)
		}
	}
	for _, in := range []string{`{"poll_seconds":2}`, `{"poll_seconds":301}`, `[1]`, `{"poll_seconds":"x"}`} {
		if _, err := parseConfig(json.RawMessage(in)); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestNames(t *testing.T) {
	if text("en", "ambilight_style") != "Ambilight style" || text("de", "online") != "Erreichbar" || text("fr", "online") != "Erreichbar" || text("en-US", "player") != "TV" {
		t.Error("names")
	}
	for k, v := range capNames {
		if v[0] == "" || v[1] == "" {
			t.Errorf("%s", k)
		}
	}
	if styleLabel("de", "FOLLOW_VIDEO/STANDARD") != "Video folgen – Standard" || styleLabel("en", "FOLLOW_VIDEO/VIVID") != "Follow video – Vivid" {
		t.Errorf("%s | %s", styleLabel("de", "FOLLOW_VIDEO/STANDARD"), styleLabel("en", "FOLLOW_VIDEO/VIVID"))
	}
}

func TestMediaListCap(t *testing.T) {
	var l lists
	for i := 0; i < 150; i++ {
		l.channels = append(l.channels, option{ID: strconv.Itoa(i), Label: "C"})
		l.apps = append(l.apps, appEntry{ID: "a" + strconv.Itoa(i), Label: "A"})
	}
	ml := mediaList(l)
	if len(ml) != maxMedia || ml[149].Kind != "channel" || ml[150].Kind != "app" || ml[199].ID != "a49" {
		t.Errorf("len %d, %v %v", len(ml), ml[149], ml[150])
	}
}
