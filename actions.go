package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

// actionBudget keeps an action below the 10 seconds the core waits.
const actionBudget = 8500 * time.Millisecond

// Action serves the pages. All actions are admin-only; none returns the
// credentials of a pairing.
func (h *handler) Action(ctx context.Context, action string, payload json.RawMessage) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, actionBudget)
	defer cancel()
	var in struct {
		Host string `json:"host"`
		Name string `json:"name"`
		PIN  string `json:"pin"`
		ID   string `json:"id"`
	}
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &in); err != nil {
			return nil, pluginsdk.Errorf("invalid_args", "payload is not a JSON object of the expected shape")
		}
	}
	var (
		res any
		err error
	)
	switch action {
	case "list":
		res = h.actionList()
	case "discover":
		res = h.actionDiscover(ctx)
	case "pair_start":
		res, err = h.actionPairStart(ctx, in.Host, in.Name)
	case "pair_confirm":
		res, err = h.actionPairConfirm(ctx, in.Host, in.PIN, in.Name)
	case "remove":
		res, err = h.actionRemove(in.ID)
	default:
		return nil, pluginsdk.Errorf("unknown_action", "unknown action")
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(res)
}

type tvInfo struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Model string `json:"model"`
	Host  string `json:"host"`
	State string `json:"state"` // on, standby, offline, unknown
	API   int    `json:"api"`
}

func (h *handler) actionList() map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := []tvInfo{}
	for _, rt := range h.sortedRTs() {
		state := rt.state
		if !rt.known {
			state = "unknown"
		}
		list = append(list, tvInfo{ID: rt.rec.ID, Name: rt.rec.Name, Model: rt.rec.Model, Host: rt.rec.Host, State: state, API: rt.rec.Ver})
	}
	return map[string]any{"tvs": list}
}

type foundInfo struct {
	Host    string `json:"host"`
	Name    string `json:"name"`
	Model   string `json:"model"`
	Paired  bool   `json:"paired"`
	NeedPIN bool   `json:"needs_pin"`
}

func (h *handler) actionDiscover(ctx context.Context) map[string]any {
	found := discoverTVs(ctx, h.ssdp, h.ports)
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []foundInfo{}
	for _, f := range found {
		id := tvID(f.Probe.Sys, f.Host)
		_, paired := h.tvs[id]
		if !paired { // the serial may be hidden before pairing: fall back to the address
			for _, rt := range h.tvs {
				if rt.rec.Host == f.Host {
					paired = true
				}
			}
		}
		out = append(out, foundInfo{Host: f.Host, Name: f.Name, Model: f.Model, Paired: paired, NeedPIN: f.Probe.Secure})
	}
	return map[string]any{"tvs": out}
}

func (h *handler) actionPairStart(ctx context.Context, host, name string) (map[string]any, error) {
	if err := validHost(host); err != nil {
		return nil, pluginsdk.Errorf("invalid_host", "not a valid address: %v", err)
	}
	if len([]rune(name)) > 64 {
		return nil, pluginsdk.Errorf("invalid_args", "name is too long")
	}
	name = clean(name, 64)
	h.mu.Lock()
	h.dropExpiredPending()
	_, replacing := h.pending[host]
	if !replacing && len(h.pending) >= maxPending {
		h.mu.Unlock()
		return nil, pluginsdk.Errorf("too_many_pending", "too many pairings are waiting for a PIN")
	}
	h.mu.Unlock()
	pr, err := probeTV(ctx, host, h.ports)
	if err != nil {
		return nil, pluginsdk.Errorf("unreachable", "no Philips TV answered at this address")
	}
	if !pr.Secure { // older sets: no pairing at all
		rec, err := h.recordFor(ctx, host, name, pr, nil)
		if err != nil {
			return nil, err
		}
		if err := h.addTV(rec); err != nil {
			return nil, err
		}
		return map[string]any{"status": "added", "id": rec.ID, "name": rec.Name}, nil
	}
	st, err := pairRequest(ctx, host, h.ports, pr)
	if err != nil {
		return nil, pairErr(err)
	}
	st.Name = name
	h.mu.Lock()
	h.pending[host] = st
	h.mu.Unlock()
	return map[string]any{"status": "pin_required", "host": host, "name": firstNonEmpty(name, pr.Sys.Name, "Philips TV"),
		"seconds": int(time.Until(st.Expires).Seconds())}, nil
}

// dropExpiredPending forgets pairings whose PIN ran out. The caller holds h.mu.
func (h *handler) dropExpiredPending() {
	now := time.Now()
	for k, p := range h.pending {
		if now.After(p.Expires) {
			delete(h.pending, k)
		}
	}
}

func pairErr(err error) error {
	switch {
	case errors.Is(err, errWrongPIN):
		return pluginsdk.Errorf("wrong_pin", "PIN wrong or expired")
	case errors.Is(err, errCertChanged):
		return pluginsdk.Errorf("cert_changed", "a different device answered than the one that showed the PIN")
	case isUnreachable(err):
		return pluginsdk.Errorf("unreachable", "the TV does not answer")
	}
	return pluginsdk.Errorf("pair_failed", "the TV refused the pairing")
}

func (h *handler) actionPairConfirm(ctx context.Context, host, pin, name string) (map[string]any, error) {
	if err := validHost(host); err != nil {
		return nil, pluginsdk.Errorf("invalid_host", "not a valid address: %v", err)
	}
	if !validPIN(pin) {
		return nil, pluginsdk.Errorf("invalid_pin", "the PIN has 4 to 8 digits")
	}
	h.mu.Lock()
	h.dropExpiredPending()
	st := h.pending[host]
	delete(h.pending, host) // a PIN is tried once; a new attempt asks the TV for a new one
	h.mu.Unlock()
	if st == nil {
		return nil, pluginsdk.Errorf("pair_expired", "start the pairing again")
	}
	if err := pairGrant(ctx, host, h.ports, st, pin); err != nil {
		return nil, pairErr(err)
	}
	rec, err := h.recordFor(ctx, host, firstNonEmpty(clean(name, 64), st.Name), st.Probe, st)
	if err != nil {
		return nil, err
	}
	if err := h.addTV(rec); err != nil {
		return nil, err
	}
	return map[string]any{"status": "added", "id": rec.ID, "name": rec.Name}, nil
}

// recordFor builds the stored record of a TV. With a pairing it reads
// /system again, now authorized, as the serial number may be hidden before.
func (h *handler) recordFor(ctx context.Context, host, name string, pr probeResult, st *pairState) (storedTV, error) {
	rec := storedTV{Host: host, Secure: pr.Secure, Ver: pr.Ver, Fingerprint: pr.Fingerprint}
	sys := pr.Sys
	if st != nil {
		rec.User, rec.AuthKey = st.DeviceID, st.AuthKey
		c := newConn(connOpts{host: host, secure: true, ver: pr.Ver, ports: h.ports, user: st.DeviceID, pass: st.AuthKey, pin: pr.Fingerprint})
		var raw json.RawMessage
		if err := c.get(ctx, "system", &raw); err == nil {
			if s, ok := parseSystem(raw); ok {
				sys = s
			}
		}
		c.close()
	}
	rec.ID = tvID(sys, host)
	rec.Model, rec.Software = sys.Model, sys.Software
	rec.Name = firstNonEmpty(name, sys.Name, "Philips TV")
	if rec.Secure && pr.Fingerprint == "" {
		return storedTV{}, pluginsdk.Errorf("pair_failed", "the TV's certificate could not be read")
	}
	return rec, nil
}

// addTV stores a TV and starts reporting it; a TV with the same ID is
// replaced (pairing again), keeping the name the user chose before.
func (h *handler) addTV(rec storedTV) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	old := h.tvs[rec.ID]
	if old == nil && len(h.tvs) >= maxTVs {
		return pluginsdk.Errorf("too_many_tvs", "at most %d TVs", maxTVs)
	}
	if old != nil {
		rec.Features = old.rec.Features
	}
	recs := h.recordsLocked()
	replaced := false
	for i := range recs {
		if recs[i].ID == rec.ID {
			recs[i], replaced = rec, true
		}
	}
	if !replaced {
		recs = append(recs, rec)
	}
	if err := (store{h.dataDir}).save(recs); err != nil {
		h.out.Logf("error", "saving the paired TVs failed: %v", err)
		return pluginsdk.Errorf("storage_failed", "the pairing could not be saved")
	}
	rt := h.newRT(rec)
	if old != nil {
		rt.lists, rt.known, rt.state = old.lists, old.known, old.state
		old.c.close()
	}
	h.tvs[rec.ID] = rt
	h.report(rt)
	if ctx := h.ctx; ctx != nil && !h.manual {
		go h.poll(ctx, rt)
	}
	return nil
}

func (h *handler) recordsLocked() []storedTV {
	recs := make([]storedTV, 0, len(h.tvs))
	for _, rt := range h.sortedRTs() {
		recs = append(recs, rt.rec)
	}
	return recs
}

// saveLocked writes the list after a change of a record (features).
func (h *handler) saveLocked() {
	if err := (store{h.dataDir}).save(h.recordsLocked()); err != nil {
		h.out.Logf("warn", "saving the paired TVs failed: %v", err)
	}
}

func (h *handler) actionRemove(id string) (map[string]any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rt := h.tvs[id]
	if rt == nil {
		return nil, pluginsdk.Errorf("not_found", "no such TV")
	}
	var recs []storedTV
	for _, r := range h.recordsLocked() {
		if r.ID != id {
			recs = append(recs, r)
		}
	}
	if err := (store{h.dataDir}).save(recs); err != nil {
		h.out.Logf("error", "saving the paired TVs failed: %v", err)
		return nil, pluginsdk.Errorf("storage_failed", "the TV could not be removed")
	}
	delete(h.tvs, id)
	rt.c.close()
	if err := h.out.RemoveDevice(id); err != nil {
		h.out.Logf("warn", "removing %s failed: %v", rt.rec.Name, err)
	}
	return map[string]any{"removed": id}, nil
}
