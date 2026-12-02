package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

// capKeys are the capabilities that have a state (the buttons are only
// available or not).
func (rt *tvRT) stateKeys() []string {
	keys := []string{"player", "mute", "source", "channel", "app", "nowplaying", "ambilight", "ambilight_style", "model", "software", "api"}
	for _, k := range keyButtons {
		keys = append(keys, k.key)
	}
	return keys
}

// setOffline marks everything unavailable with a reason; online says false.
// The caller holds h.mu.
func (h *handler) setOffline(rt *tvRT, reason string) {
	for _, k := range rt.stateKeys() {
		h.put(rt, k, pluginsdk.Unavailable, reason, nil)
	}
	h.put(rt, "online", pluginsdk.Available, "", map[string]any{"on": false})
	rt.state = "offline"
}

// reasonFor turns a poll error into an availability reason and a warning key.
func (h *handler) reasonFor(err error) (reason, key string) {
	switch {
	case errors.Is(err, errUnauthorized):
		return text(h.locale, "reason_unauthorized"), "unauthorized"
	case errors.Is(err, errCertChanged):
		return text(h.locale, "reason_cert"), "cert"
	case isUnreachable(err):
		return pluginsdk.ReasonNoResponse, "offline"
	}
	return pluginsdk.ReasonNoResponse, "error"
}

// goOffline reports the TV as gone; one warning per change of the cause.
func (h *handler) goOffline(rt *tvRT, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tvs[rt.rec.ID] != rt {
		return // removed or replaced meanwhile
	}
	reason, key := h.reasonFor(err)
	rt.known = true
	if rt.warned != key {
		level := "warn"
		if key == "offline" && rt.warned == "" {
			level = "info" // a TV that is simply off is normal
		}
		h.out.Logf(level, "%s: %s", rt.rec.Name, describe(err))
		rt.warned = key
	}
	h.setOffline(rt, reason)
}

// describe says what is wrong without quoting URLs or answers of the TV.
func describe(err error) string {
	switch {
	case errors.Is(err, errUnauthorized):
		return "the TV rejected the pairing; pair it again"
	case errors.Is(err, errCertChanged):
		return "the TV's certificate changed; pair it again"
	case isUnreachable(err):
		return "the TV does not answer (off or not reachable)"
	}
	return "unexpected answer of the TV"
}

// obs is what one poll found out.
type obs struct {
	power            string // "On" or "Standby"
	vol              *volume
	srcID            string // old API
	chanID, chanName string
	chanKnown        bool
	appID            string
	appPkg           string
	appKnown         bool
	ambilight        *bool
	style            string
	fetchedLists     *lists
}

// poll reads the state of one TV and reports it.
func (h *handler) poll(ctx context.Context, rt *tvRT) {
	rt.pollMu.Lock()
	defer rt.pollMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	c, ver := rt.c, rt.rec.Ver
	var o obs

	o.power = "On"
	if ver >= 5 {
		var ps struct {
			Power string `json:"powerstate"`
		}
		switch err := c.get(ctx, "powerstate", &ps); {
		case err == nil:
			o.power = ps.Power
		case isMissing(err) || isBad(err):
			// An older model without the endpoint: it answers, so it is on.
		default:
			if ctx.Err() == nil {
				h.goOffline(rt, err)
			}
			return
		}
	}

	if o.power == "On" {
		var v struct {
			Muted bool `json:"muted"`
			Cur   int  `json:"current"`
			Min   int  `json:"min"`
			Max   int  `json:"max"`
		}
		switch err := c.get(ctx, "audio/volume", &v); {
		case err == nil:
			o.vol = &volume{cur: v.Cur, min: v.Min, max: v.Max, muted: v.Muted, ok: v.Max > v.Min}
		case isMissing(err) || isBad(err):
		default:
			if ctx.Err() == nil {
				h.goOffline(rt, err)
			}
			return
		}

		h.mu.Lock()
		due := rt.lists.fetched.IsZero() || time.Since(rt.lists.fetched) > listsEvery
		h.mu.Unlock()
		if due {
			l, err := fetchLists(ctx, c, ver)
			if err != nil {
				if ctx.Err() == nil {
					h.goOffline(rt, err)
				}
				return
			}
			o.fetchedLists = &l
		}

		if err := h.readActivity(ctx, rt, &o); err != nil {
			if ctx.Err() == nil {
				h.goOffline(rt, err)
			}
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	h.publish(rt, &o)
}

// readActivity reads what is running: channel, app, source, Ambilight.
func (h *handler) readActivity(ctx context.Context, rt *tvRT, o *obs) error {
	c, ver := rt.c, rt.rec.Ver
	fatal := func(err error) bool { return err != nil && !isMissing(err) && !isBad(err) }
	if ver == 1 {
		var cur struct {
			ID string `json:"id"`
		}
		if err := c.get(ctx, "sources/current", &cur); fatal(err) {
			return err
		} else if err == nil {
			o.srcID = cur.ID
		}
		if err := c.get(ctx, "channels/current", &cur); fatal(err) {
			return err
		} else if err == nil {
			o.chanID, o.chanKnown = cur.ID, cur.ID != ""
		}
		return nil
	}
	var tv struct {
		Channel struct {
			CCID json.Number `json:"ccid"`
			Name string      `json:"name"`
		} `json:"channel"`
	}
	if err := c.get(ctx, "activities/tv", &tv); fatal(err) {
		return err
	} else if err == nil && tv.Channel.CCID != "" {
		o.chanID, o.chanName, o.chanKnown = tv.Channel.CCID.String(), clean(tv.Channel.Name, 64), true
	}
	var act struct {
		Component struct {
			Package string `json:"packageName"`
			Class   string `json:"className"`
		} `json:"component"`
	}
	if err := c.get(ctx, "activities/current", &act); fatal(err) {
		return err
	} else if err == nil && act.Component.Package != "" {
		o.appKnown, o.appPkg, o.appID = true, act.Component.Package, act.Component.Package+"/"+act.Component.Class
	}
	var pw struct {
		Power string `json:"power"`
	}
	if err := c.get(ctx, "ambilight/power", &pw); fatal(err) {
		return err
	} else if err == nil {
		on := pw.Power == "On"
		o.ambilight = &on
		var cfg struct {
			Style   string `json:"styleName"`
			Setting string `json:"menuSetting"`
		}
		if err := c.get(ctx, "ambilight/currentconfiguration", &cfg); fatal(err) {
			return err
		} else if err == nil && cfg.Style != "" {
			o.style = cfg.Style
			if cfg.Setting != "" {
				o.style += "/" + cfg.Setting
			}
		}
	}
	return nil
}

// publish merges what a poll found into the runtime and reports the states.
func (h *handler) publish(rt *tvRT, o *obs) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tvs[rt.rec.ID] != rt {
		return // removed or replaced meanwhile
	}
	rt.known = true
	if rt.warned != "" {
		h.out.Logf("info", "%s: reachable again", rt.rec.Name)
		rt.warned = ""
	}
	if o.fetchedLists != nil {
		rt.lists = *o.fetchedLists
		f := features{Sources: len(rt.lists.sources) > 0, Channels: len(rt.lists.channels) > 0, Apps: rt.lists.hasApps,
			Ambilight: rt.lists.ambilight, Styles: len(rt.lists.styles) > 0}
		if f != rt.rec.Features {
			rt.rec.Features = f
			h.saveLocked()
		}
		h.report(rt)
	}
	h.put(rt, "online", pluginsdk.Available, "", map[string]any{"on": true})
	h.put(rt, "model", pluginsdk.Available, "", map[string]any{"value": rt.rec.Model})
	h.put(rt, "software", pluginsdk.Available, "", map[string]any{"value": rt.rec.Software})
	h.put(rt, "api", pluginsdk.Available, "", map[string]any{"value": rt.rec.Ver})
	if o.power != "On" {
		rt.state = "standby"
		h.put(rt, "player", pluginsdk.Available, "", map[string]any{"on": false})
		h.put(rt, "nowplaying", pluginsdk.Available, "", map[string]any{"value": ""})
		return
	}
	rt.state = "on"
	player := map[string]any{"on": true}
	if o.vol != nil {
		rt.vol = *o.vol
		if o.vol.ok {
			player["volume"] = volumePercent(*o.vol)
		}
		h.put(rt, "mute", pluginsdk.Available, "", map[string]any{"on": o.vol.muted})
	}
	h.put(rt, "player", pluginsdk.Available, "", player)
	for _, k := range keyButtons {
		h.put(rt, k.key, pluginsdk.Available, "", nil)
	}
	h.publishActivity(rt, o)
}

// publishActivity reports source, channel, app, now playing and Ambilight.
func (h *handler) publishActivity(rt *tvRT, o *obs) {
	playTV := !o.appKnown || o.appPkg == playTVPackage
	now := ""
	switch {
	case rt.rec.Ver == 1:
		for _, s := range rt.lists.sources {
			if s.ID == o.srcID {
				now = s.Label
			}
		}
		if o.srcID != "" {
			h.put(rt, "source", pluginsdk.Available, "", map[string]any{"option": o.srcID})
		}
		if o.srcID == "tv" || o.srcID == "" {
			now = firstNonEmpty(channelLabel(rt.lists.channels, o.chanID), now)
		}
	case playTV:
		now = firstNonEmpty(o.chanName, channelLabel(rt.lists.channels, o.chanID))
	default:
		for _, a := range rt.lists.apps {
			if a.ID == o.appID {
				now = a.Label
			}
		}
	}
	if o.chanKnown && playTV {
		h.put(rt, "channel", pluginsdk.Available, "", map[string]any{"option": o.chanID})
	}
	if o.appKnown {
		for _, a := range rt.lists.apps {
			if a.ID == o.appID {
				h.put(rt, "app", pluginsdk.Available, "", map[string]any{"option": o.appID})
			}
		}
	}
	h.put(rt, "nowplaying", pluginsdk.Available, "", map[string]any{"value": now})
	if o.ambilight != nil {
		h.put(rt, "ambilight", pluginsdk.Available, "", map[string]any{"on": *o.ambilight})
		if o.style != "" {
			h.put(rt, "ambilight_style", pluginsdk.Available, "", map[string]any{"option": o.style})
		}
	}
}

func channelLabel(chs []option, id string) string {
	for _, c := range chs {
		if c.ID == id {
			return c.Label
		}
	}
	return ""
}

// volumePercent maps the TV's range onto 0–100.
func volumePercent(v volume) int {
	if v.max <= v.min {
		return 0
	}
	p := (v.cur - v.min) * 100 / (v.max - v.min)
	return max(0, min(100, p))
}

// volumeTarget maps 0–100 onto the TV's range.
func volumeTarget(v volume, percent float64) int {
	t := v.min + int(percent*float64(v.max-v.min)/100+0.5)
	return max(v.min, min(v.max, t))
}
