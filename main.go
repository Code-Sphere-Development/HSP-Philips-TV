// Command plugin-philipstv controls Philips TVs with the JointSpace API (see
// plugin/plugin.yaml).
package main

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

const maxTVs = 20

// sink is what the handler reports to (the SDK client).
type sink interface {
	UpsertDevice(pluginsdk.Device) error
	RemoveDevice(extID string) error
	StateWithReason(extCapID string, avail pluginsdk.Availability, reason string, reported any) error
	Logf(level, format string, args ...any)
}

// volume is the volume range and value last read from the TV.
type volume struct {
	cur, min, max int
	muted         bool
	ok            bool
}

// tvRT is a paired TV at runtime. Fields below mu are guarded by handler.mu.
type tvRT struct {
	rec    storedTV
	c      *conn
	pollMu sync.Mutex // one poll at a time

	known   bool   // a poll has finished
	state   string // "on", "standby", "offline"
	vol     volume
	lists   lists
	sent    map[string]string // last report per capability
	devSig  string
	warned  string
	curApp  string
	curChan string
}

type handler struct {
	mu      sync.Mutex
	out     sink
	ctx     context.Context
	locale  string
	cfg     config
	dataDir string
	tvs     map[string]*tvRT
	pending map[string]*pairState // by host

	// Seams (zero values select the real ones).
	ports     portPair
	ssdp      ssdpSeams
	manual    bool // no loop: tests call pollAll themselves
	tickEvery time.Duration
	cmdDelay  time.Duration // pause before the second refresh after a command (default 2 s)
}

func main() { pluginsdk.Run("philipstv", &handler{}) }

func (h *handler) Start(ctx context.Context, c *pluginsdk.Client, raw json.RawMessage) error {
	h.mu.Lock()
	h.locale = c.Locale()
	if h.dataDir == "" {
		h.dataDir = os.Getenv(pluginsdk.EnvData)
	}
	h.mu.Unlock()
	return h.start(ctx, c, raw)
}

func (h *handler) start(ctx context.Context, out sink, raw json.RawMessage) error {
	h.mu.Lock()
	h.out, h.ctx = out, ctx
	h.tvs = map[string]*tvRT{}
	h.pending = map[string]*pairState{}
	h.mu.Unlock()
	cfg, err := parseConfig(raw)
	if err != nil {
		out.Logf("warn", "Philips TV plugin configuration invalid: %v", err)
		cfg = config{PollSeconds: defaultPollSeconds}
	}
	h.mu.Lock()
	h.cfg = cfg
	h.mu.Unlock()
	recs, skipped, err := store{h.dataDir}.load()
	if err != nil {
		out.Logf("warn", "reading the paired TVs failed: %v", err)
	}
	for _, s := range skipped {
		out.Logf("warn", "skipped a stored TV, %s", s)
	}
	h.mu.Lock()
	for _, r := range recs {
		rt := h.newRT(r)
		h.tvs[r.ID] = rt
		h.report(rt)
	}
	h.mu.Unlock()
	if !h.manual {
		go h.loop(ctx)
	}
	return nil
}

// ConfigChanged applies a new configuration live; an invalid one is rejected.
func (h *handler) ConfigChanged(_ context.Context, raw json.RawMessage) error {
	cfg, err := parseConfig(raw)
	if err != nil {
		return err
	}
	h.mu.Lock()
	h.cfg = cfg
	h.mu.Unlock()
	return nil
}

func (h *handler) Snapshot(context.Context, string) ([]byte, string, error) {
	return nil, "", pluginsdk.Errorf("unsupported", "the Philips TV plugin has no snapshots")
}

// newRT builds the runtime of a stored TV. The caller holds h.mu.
func (h *handler) newRT(r storedTV) *tvRT {
	c := newConn(connOpts{host: r.Host, secure: r.Secure, ver: r.Ver, ports: h.ports, user: r.User, pass: r.AuthKey, pin: r.Fingerprint})
	return &tvRT{rec: r, c: c, state: "offline", sent: map[string]string{}}
}

func (h *handler) loop(ctx context.Context) {
	go h.pollAll(ctx) // do not wait a whole interval for the first state
	for {
		every := h.tickEvery
		if every == 0 {
			h.mu.Lock()
			every = h.cfg.pollEvery()
			h.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
			h.pollAll(ctx)
		}
	}
}

// pollAll polls every TV at once and returns when all polls are done.
func (h *handler) pollAll(ctx context.Context) {
	h.mu.Lock()
	rts := make([]*tvRT, 0, len(h.tvs))
	for _, rt := range h.tvs {
		rts = append(rts, rt)
	}
	h.mu.Unlock()
	var wg sync.WaitGroup
	for _, rt := range rts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.poll(ctx, rt)
		}()
	}
	wg.Wait()
}

func (h *handler) sortedRTs() []*tvRT {
	out := make([]*tvRT, 0, len(h.tvs))
	for _, rt := range h.tvs {
		out = append(out, rt)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].rec.Name), strings.ToLower(out[j].rec.Name)
		if a != b {
			return a < b
		}
		return out[i].rec.ID < out[j].rec.ID
	})
	return out
}

// --- device model ---------------------------------------------------------------

// remoteKeys are the key names of send_key (core names first, then extras)
// and the JointSpace key each one presses.
var remoteKeys = []struct{ name, jskey string }{
	{"home", "Home"}, {"back", "Back"}, {"select", "Confirm"},
	{"up", "CursorUp"}, {"down", "CursorDown"}, {"left", "CursorLeft"}, {"right", "CursorRight"},
	{"menu", "Options"}, {"play_pause", "PlayPause"}, {"volume_up", "VolumeUp"}, {"volume_down", "VolumeDown"},
	{"channel_up", "ChannelStepUp"}, {"channel_down", "ChannelStepDown"},
	{"info", "Info"}, {"source", "Source"},
}

// maxMedia is the most entries of media_list the core takes.
const maxMedia = 200

func capID(rt *tvRT, key string) string { return rt.rec.ID + "/" + key }

func selectAttrs(o []option, label func(option) string) map[string]any {
	ids := make([]string, 0, len(o))
	labels := map[string]string{}
	for _, x := range o {
		ids = append(ids, x.ID)
		labels[x.ID] = label(x)
	}
	return map[string]any{"options": ids, "value_labels": labels}
}

// mediaEntry is one entry of media_list.
type mediaEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// mediaList is the channels followed by the apps, at most maxMedia in all.
func mediaList(l lists) []mediaEntry {
	out := make([]mediaEntry, 0, min(maxMedia, len(l.channels)+len(l.apps)))
	for _, c := range l.channels {
		if len(out) < maxMedia {
			out = append(out, mediaEntry{ID: c.ID, Name: c.Label, Kind: "channel"})
		}
	}
	for _, a := range l.apps {
		if len(out) < maxMedia {
			out = append(out, mediaEntry{ID: a.ID, Name: a.Label, Kind: "app"})
		}
	}
	return out
}

// sourceNames are the labels of the sources, each once.
func sourceNames(src []option) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(src))
	for _, s := range src {
		if !seen[s.Label] {
			seen[s.Label] = true
			out = append(out, s.Label)
		}
	}
	return out
}

// playerAttrs are the attributes of the player: what it can be told to do and
// the lists to choose from.
func playerAttrs(f features, l lists) map[string]any {
	cmds := []string{"mute"}
	attrs := map[string]any{}
	if f.Sources && len(l.sources) > 0 {
		cmds = append(cmds, "select_source")
		attrs["source_list"] = sourceNames(l.sources)
	}
	if ml := mediaList(l); (f.Channels || f.Apps) && len(ml) > 0 {
		cmds = append(cmds, "play_media")
		attrs["media_list"] = ml
	}
	cmds = append(cmds, "send_key")
	keys := make([]string, len(remoteKeys))
	for i, k := range remoteKeys {
		keys[i] = k.name
	}
	attrs["supported_commands"], attrs["keys"] = cmds, keys
	return attrs
}

// device is the device with all its capabilities. The optional ones follow
// what the TV was seen to offer (kept in the store), so they do not come and
// go with the TV's power state. The caller holds h.mu.
func (h *handler) device(rt *tvRT) pluginsdk.Device {
	id, loc, f := rt.rec.ID, h.locale, rt.rec.Features
	name := func(k string) string { return text(loc, k) }
	caps := []pluginsdk.Capability{
		{ExternalID: id + "/player", Key: "player", Name: name("player"), Type: pluginsdk.TypeMediaPlayer, ConfirmsState: true,
			Attributes: playerAttrs(f, rt.lists)},
	}
	if f.Ambilight {
		caps = append(caps, pluginsdk.Capability{ExternalID: id + "/ambilight", Key: "ambilight", Name: name("ambilight"), Type: pluginsdk.TypeSwitch, ConfirmsState: true})
	}
	if f.Styles {
		caps = append(caps, pluginsdk.Capability{ExternalID: id + "/ambilight_style", Key: "ambilight_style", Name: name("ambilight_style"), Type: pluginsdk.TypeSelect,
			Attributes: selectAttrs(rt.lists.styles, func(o option) string { return styleLabel(loc, o.ID) })})
	}
	caps = append(caps, pluginsdk.Capability{ExternalID: id + "/online", Key: "online", Name: name("online"), Type: pluginsdk.TypeBinarySensor, DisplayHint: "connectivity"})
	caps = append(caps,
		pluginsdk.Capability{ExternalID: id + "/model", Key: "model", Name: name("model"), Type: pluginsdk.TypeSensor, Diagnostic: true},
		pluginsdk.Capability{ExternalID: id + "/software", Key: "software", Name: name("software"), Type: pluginsdk.TypeSensor, Diagnostic: true},
		pluginsdk.Capability{ExternalID: id + "/api", Key: "api", Name: name("api"), Type: pluginsdk.TypeSensor, Diagnostic: true})
	return pluginsdk.Device{
		ExternalID: id, Name: rt.rec.Name, Manufacturer: "Philips", Model: rt.rec.Model,
		Identifiers:  []pluginsdk.Identifier{{Kind: "ip", Value: rt.rec.Host}},
		Capabilities: caps,
	}
}

// report sends the device if it changed since the last report. The caller
// holds h.mu.
func (h *handler) report(rt *tvRT) {
	d := h.device(rt)
	sig, _ := json.Marshal(d)
	if string(sig) == rt.devSig {
		return
	}
	if err := h.out.UpsertDevice(d); err != nil {
		h.out.Logf("warn", "reporting %s failed: %v", rt.rec.Name, err)
		return
	}
	rt.devSig = string(sig)
	if !rt.known {
		h.setOffline(rt, pluginsdk.ReasonNoResponse)
	}
}

// put reports a state unless it equals the last one sent. The caller holds h.mu.
func (h *handler) put(rt *tvRT, key string, avail pluginsdk.Availability, reason string, reported any) {
	b, _ := json.Marshal(reported)
	sig := string(avail) + "|" + reason + "|" + string(b)
	id := capID(rt, key)
	if rt.sent[id] == sig {
		return
	}
	if err := h.out.StateWithReason(id, avail, reason, reported); err != nil {
		h.out.Logf("warn", "reporting a state of %s failed: %v", rt.rec.Name, err)
		return
	}
	rt.sent[id] = sig
}
