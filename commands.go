package main

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

// mapErr turns an error of the TV connection into an SDK error code.
func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errUnauthorized):
		return pluginsdk.Errorf("unauthorized", "the TV rejected the pairing; pair it again")
	case errors.Is(err, errCertChanged):
		return pluginsdk.Errorf("cert_changed", "the TV's certificate changed; pair it again")
	case isUnreachable(err):
		return pluginsdk.ErrUnavailable
	case isMissing(err):
		return pluginsdk.Errorf("unsupported", "the TV does not support this")
	}
	return pluginsdk.Errorf("tv_error", "the TV refused the command")
}

// find returns the TV and the capability key of extCapID.
func (h *handler) find(extCapID string) (*tvRT, string) {
	id, key, ok := strings.Cut(extCapID, "/")
	if !ok {
		return nil, ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.tvs[id], key
}

func strArg(args map[string]any, name string) (string, error) {
	s, ok := args[name].(string)
	if !ok || s == "" || len(s) > 512 {
		return "", pluginsdk.Errorf("invalid_args", "%s must be a text", name)
	}
	return s, nil
}

// Command carries out a command and refreshes the state right after.
func (h *handler) Command(ctx context.Context, extCapID, name string, args map[string]any) error {
	rt, key := h.find(extCapID)
	if rt == nil {
		return pluginsdk.Errorf("invalid_args", "unknown capability")
	}
	err := h.run(ctx, rt, key, name, args)
	if err == nil || !errors.Is(err, pluginsdk.ErrUnavailable) {
		h.refreshSoon(rt)
	}
	return err
}

// refreshSoon polls now and once more after a short pause (the TV needs a
// moment to settle, e.g. after power or source changes).
func (h *handler) refreshSoon(rt *tvRT) {
	h.mu.Lock()
	ctx, delay := h.ctx, h.cmdDelay
	h.mu.Unlock()
	if ctx == nil {
		return
	}
	if delay == 0 {
		delay = 2 * time.Second
	}
	h.poll(ctx, rt)
	go func() {
		select {
		case <-ctx.Done():
		case <-time.After(delay):
			h.poll(ctx, rt)
		}
	}()
}

func (h *handler) key(ctx context.Context, rt *tvRT, jskey string) error {
	return mapErr(rt.c.post(ctx, "input/key", map[string]string{"key": jskey}, nil))
}

func (h *handler) volumeNow(ctx context.Context, rt *tvRT) (volume, error) {
	h.mu.Lock()
	v := rt.vol
	h.mu.Unlock()
	if v.ok {
		return v, nil
	}
	var in struct {
		Muted bool `json:"muted"`
		Cur   int  `json:"current"`
		Min   int  `json:"min"`
		Max   int  `json:"max"`
	}
	if err := rt.c.get(ctx, "audio/volume", &in); err != nil {
		return volume{}, mapErr(err)
	}
	v = volume{cur: in.Cur, min: in.Min, max: in.Max, muted: in.Muted, ok: in.Max > in.Min}
	if !v.ok {
		return v, pluginsdk.Errorf("unsupported", "the TV reports no volume range")
	}
	return v, nil
}

func (h *handler) run(ctx context.Context, rt *tvRT, key, name string, args map[string]any) error {
	c := rt.c
	switch key {
	case "player":
		return h.runPlayer(ctx, rt, name, args)
	case "ambilight":
		var power string
		switch name {
		case "turn_on":
			power = "On"
		case "turn_off":
			power = "Off"
		case "toggle":
			var cur struct {
				Power string `json:"power"`
			}
			if err := c.get(ctx, "ambilight/power", &cur); err != nil {
				return mapErr(err)
			}
			power = "On"
			if cur.Power == "On" {
				power = "Off"
			}
		default:
			return pluginsdk.Errorf("invalid_args", "unknown command")
		}
		return mapErr(c.post(ctx, "ambilight/power", map[string]string{"power": power}, nil))
	case "ambilight_style":
		if name != "select_option" {
			return pluginsdk.Errorf("invalid_args", "unknown command")
		}
		opt, err := strArg(args, "option")
		if err != nil {
			return err
		}
		return h.runSelect(ctx, rt, key, opt)
	case "online", "model", "software", "api":
		return pluginsdk.Errorf("invalid_args", "capability takes no commands")
	}
	return pluginsdk.Errorf("invalid_args", "unknown capability")
}

func (h *handler) runPlayer(ctx context.Context, rt *tvRT, name string, args map[string]any) error {
	c := rt.c
	switch name {
	case "turn_on", "turn_off":
		state := "On"
		if name == "turn_off" {
			state = "Standby"
		}
		if rt.rec.Ver == 1 { // no powerstate: the standby key toggles
			if name == "turn_on" {
				return pluginsdk.Errorf("unsupported", "this TV cannot be switched on over the network")
			}
			return h.key(ctx, rt, "Standby")
		}
		err := c.post(ctx, "powerstate", map[string]string{"powerstate": state}, nil)
		if name == "turn_on" && isUnreachable(err) {
			return pluginsdk.Errorf("unavailable", "the TV does not answer; switching it on from standby needs the network standby setting (switch on over WiFi/LAN)")
		}
		return mapErr(err)
	case "play":
		return h.key(ctx, rt, "Play")
	case "pause":
		return h.key(ctx, rt, "Pause")
	case "next":
		return h.key(ctx, rt, "Next")
	case "previous":
		return h.key(ctx, rt, "Previous")
	case "mute":
		m, ok := args["muted"].(bool)
		if !ok {
			return pluginsdk.Errorf("invalid_args", "muted must be true or false")
		}
		v, err := h.volumeNow(ctx, rt)
		if err != nil {
			return err
		}
		return mapErr(c.post(ctx, "audio/volume", map[string]any{"current": v.cur, "muted": m}, nil))
	case "select_source":
		src, err := strArg(args, "source")
		if err != nil {
			return err
		}
		return h.runSelect(ctx, rt, "source", src)
	case "play_media":
		id, err := strArg(args, "id")
		if err != nil {
			return err
		}
		kind, _ := args["kind"].(string)
		return h.runPlay(ctx, rt, id, kind)
	case "send_key":
		k, err := strArg(args, "key")
		if err != nil {
			return err
		}
		for _, rk := range remoteKeys {
			if rk.name == k {
				return h.key(ctx, rt, rk.jskey)
			}
		}
		return pluginsdk.Errorf("invalid_args", "unknown key")
	case "set_volume":
		p, ok := args["value"].(float64)
		if !ok || p < 0 || p > 100 {
			return pluginsdk.Errorf("invalid_args", "value must be a number from 0 to 100")
		}
		v, err := h.volumeNow(ctx, rt)
		if err != nil {
			return err
		}
		return mapErr(c.post(ctx, "audio/volume", map[string]any{"current": volumeTarget(v, p), "muted": false}, nil))
	}
	return pluginsdk.Errorf("invalid_args", "unknown command")
}

func (h *handler) runSelect(ctx context.Context, rt *tvRT, key, opt string) error {
	h.mu.Lock()
	l := rt.lists
	ver := rt.rec.Ver
	h.mu.Unlock()
	has := func(o []option) bool {
		for _, x := range o {
			if x.ID == opt {
				return true
			}
		}
		return false
	}
	c := rt.c
	switch key {
	case "source":
		id := ""
		for _, s := range l.sources { // the name offered in source_list; an id works too
			if s.Label == opt {
				id = s.ID
				break
			}
		}
		if id == "" && has(l.sources) {
			id = opt
		}
		if id == "" {
			return pluginsdk.Errorf("invalid_args", "unknown source")
		}
		return mapErr(c.post(ctx, "sources/current", map[string]string{"id": id}, nil))
	case "channel":
		if !has(l.channels) {
			return pluginsdk.Errorf("invalid_args", "unknown channel")
		}
		if ver == 1 {
			return mapErr(c.post(ctx, "channels/current", map[string]string{"id": opt}, nil))
		}
		ccid, err := strconv.ParseInt(opt, 10, 64)
		if err != nil {
			return pluginsdk.Errorf("invalid_args", "unknown channel")
		}
		return mapErr(c.post(ctx, "activities/tv", map[string]any{
			"channelList": map[string]string{"id": firstNonEmpty(l.channelListID, "all")}, "channel": map[string]int64{"ccid": ccid}}, nil))
	case "app":
		for _, a := range l.apps {
			if a.ID == opt {
				return mapErr(c.post(ctx, "activities/launch", map[string]json.RawMessage{"intent": a.Intent}, nil))
			}
		}
		return pluginsdk.Errorf("invalid_args", "unknown app")
	case "ambilight_style":
		if !has(l.styles) {
			return pluginsdk.Errorf("invalid_args", "unknown style")
		}
		style, setting, _ := strings.Cut(opt, "/")
		cfg := map[string]any{"styleName": style, "isExpert": false}
		if setting != "" {
			cfg["menuSetting"] = setting
		}
		return mapErr(c.post(ctx, "ambilight/currentconfiguration", cfg, nil))
	}
	return pluginsdk.Errorf("invalid_args", "unknown capability")
}

// runPlay switches to a channel or starts an app of media_list. kind narrows
// the search; without it channels come first, as in the list.
func (h *handler) runPlay(ctx context.Context, rt *tvRT, id, kind string) error {
	h.mu.Lock()
	l := rt.lists
	h.mu.Unlock()
	listed := map[string]bool{}
	for _, m := range mediaList(l) {
		listed[m.Kind+"\x00"+m.ID] = true // only what media_list offers (capped)
	}
	switch {
	case (kind == "" || kind == "channel") && listed["channel\x00"+id]:
		return h.runSelect(ctx, rt, "channel", id)
	case (kind == "" || kind == "app") && listed["app\x00"+id]:
		return h.runSelect(ctx, rt, "app", id)
	}
	return pluginsdk.Errorf("invalid_args", "unknown channel or app")
}
