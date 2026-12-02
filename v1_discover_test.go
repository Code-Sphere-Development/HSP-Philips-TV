package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

// fakeV1 is an old set: plain http, no pairing, no powerstate.
func newFakeV1(t *testing.T) (port int, keys *[]string) {
	var mu sync.Mutex
	got := &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		p := strings.TrimPrefix(r.URL.Path, "/1/")
		switch {
		case r.URL.Path == "/6/system" || r.URL.Path == "/5/system":
			w.WriteHeader(404)
		case p == "system":
			_, _ = w.Write([]byte(`{"name":"Alter TV","model":"42PFL","api_version":{"Major":1}}`))
		case p == "audio/volume":
			_, _ = w.Write([]byte(`{"muted":false,"current":10,"min":0,"max":20}`))
		case p == "sources":
			_, _ = w.Write([]byte(`{"tv":{"name":"Watch TV"},"hdmi1":{"name":"HDMI 1"}}`))
		case p == "sources/current":
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`{"id":"hdmi1"}`))
			}
		case p == "channels":
			_, _ = w.Write([]byte(`{"a":{"name":"Eins","preset":"1"},"b":{"name":"Zwei","preset":"2"}}`))
		case p == "channels/current":
			_, _ = w.Write([]byte(`{"id":"b"}`))
		case p == "input/key":
			*got = append(*got, "key")
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	port, _ = strconv.Atoi(u.Port())
	return port, got
}

func TestOldAPIWithoutPairing(t *testing.T) {
	port, keys := newFakeV1(t)
	h := &handler{dataDir: t.TempDir(), manual: true, cmdDelay: 1, ports: portPair{https: 1, http: port}}
	out := newRecSink()
	if err := h.start(context.Background(), out, nil); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	b, err := h.Action(ctx, "pair_start", json.RawMessage(`{"host":"127.0.0.1","name":"Flur"}`))
	if err != nil || !strings.Contains(string(b), `"added"`) {
		t.Fatalf("%s %v", b, err)
	}
	var id string
	for k := range h.tvs {
		id = k
	}
	h.pollAll(ctx)
	if s := out.st(id + "/player"); s.json != `{"media_title":"HDMI 1","muted":false,"on":true,"source":"HDMI 1","volume":50}` {
		t.Errorf("player %+v", s)
	}
	pa := out.devices[id].Capabilities[0].Attributes
	if got := strings.Join(pa["supported_commands"].([]string), ","); got != "mute,select_source,play_media,send_key" {
		t.Errorf("supported_commands %s", got)
	}
	if d := out.devices[id]; d.Name != "Flur" {
		t.Errorf("name %q", d.Name)
	}
	if err := h.Command(ctx, id+"/player", "select_source", map[string]any{"source": "Watch TV"}); err != nil {
		t.Error(err)
	}
	if err := h.Command(ctx, id+"/player", "turn_on", nil); codeOf(err) != "unsupported" {
		t.Errorf("%v", err)
	}
	if err := h.Command(ctx, id+"/player", "turn_off", nil); err != nil || len(*keys) != 1 {
		t.Errorf("%v %v", err, *keys)
	}
	recs, _, _ := store{h.dataDir}.load()
	if len(recs) != 1 || recs[0].Secure || recs[0].User != "" {
		t.Errorf("%+v", recs)
	}
}

func TestDiscoverSSDP(t *testing.T) {
	f := newFakeTV(t)
	desc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		man := "TP Vision"
		if r.URL.Path == "/other" {
			man = "Somebody Else"
		}
		_, _ = w.Write([]byte(`<root><device><friendlyName>Wohnzimmer UPnP</friendlyName><manufacturer>` + man + `</manufacturer><modelName>X</modelName></device></root>`))
	}))
	defer desc.Close()
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Skip(err)
	}
	defer pc.Close()
	go func() {
		buf := make([]byte, 1024)
		for {
			_, from, err := pc.ReadFromUDP(buf)
			if err != nil {
				return
			}
			_, _ = pc.WriteToUDP([]byte("HTTP/1.1 200 OK\r\nLOCATION: "+desc.URL+"/desc.xml\r\nST: upnp:rootdevice\r\n\r\n"), from)
		}
	}()
	h, _ := newTestHandler(t, f)
	h.ssdp = ssdpSeams{target: pc.LocalAddr().String(), locals: func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("127.0.0.1")} }}
	b, err := h.Action(context.Background(), "discover", nil)
	if err != nil {
		t.Fatal(err)
	}
	var r struct{ TVs []foundInfo }
	_ = json.Unmarshal(b, &r)
	if len(r.TVs) != 1 || r.TVs[0].Host != "127.0.0.1" || r.TVs[0].Name != "Wohnzimmer" || !r.TVs[0].NeedPIN || r.TVs[0].Paired {
		t.Fatalf("%s", b)
	}
	// Paired TVs are flagged.
	pairFake(t, h)
	b, _ = h.Action(context.Background(), "discover", nil)
	_ = json.Unmarshal(b, &r)
	if len(r.TVs) != 1 || !r.TVs[0].Paired {
		t.Errorf("%s", b)
	}
	// A device of another manufacturer is ignored.
	if isPhilips("Somebody Else") || !isPhilips("Koninklijke Philips N.V.") {
		t.Error("isPhilips")
	}
}

func TestSSDPRejectsForeignLocation(t *testing.T) {
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Skip(err)
	}
	defer pc.Close()
	go func() {
		buf := make([]byte, 1024)
		for {
			_, from, err := pc.ReadFromUDP(buf)
			if err != nil {
				return
			}
			// LOCATION points to another host than the sender: ignored.
			_, _ = pc.WriteToUDP([]byte("HTTP/1.1 200 OK\r\nLOCATION: http://192.168.9.9/x.xml\r\n\r\n"), from)
		}
	}()
	got := ssdpAnswers(context.Background(), ssdpSeams{target: pc.LocalAddr().String(), locals: func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("127.0.0.1")} }})
	if len(got) != 0 {
		t.Errorf("%v", got)
	}
}

func TestVolumeMapping(t *testing.T) {
	v := volume{cur: 30, min: 0, max: 60, ok: true}
	if volumePercent(v) != 50 || volumeTarget(v, 50) != 30 || volumeTarget(v, 100) != 60 || volumeTarget(v, 0) != 0 {
		t.Error("mapping")
	}
	v = volume{cur: 10, min: 10, max: 20, ok: true}
	if volumePercent(v) != 0 || volumeTarget(v, 100) != 20 {
		t.Error("offset range")
	}
}

var _ = pluginsdk.Available
