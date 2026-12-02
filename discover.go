package main

import (
	"context"
	"encoding/xml"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// Discovery by SSDP: an M-SEARCH on each private IPv4 network of the host,
// the device description of every answer is read, and the ones made by
// Philips / TP Vision are probed for the JointSpace API. The search is bounded
// in time (a few seconds) and in the number of answers handled.

const (
	ssdpGroup      = "239.255.255.250:1900"
	ssdpListen     = 2500 * time.Millisecond
	descTimeout    = 1500 * time.Millisecond
	maxDescBytes   = 64 << 10
	maxSSDPAnswers = 64
)

// foundTV is a TV found in the network.
type foundTV struct {
	Host  string
	Name  string
	Model string
	Probe probeResult
}

// ssdpSeams are replaced in tests.
type ssdpSeams struct {
	target string              // multicast group, "" for ssdpGroup
	locals func() []netip.Addr // addresses to search from, nil: the private IPv4 addresses of the host
}

func localPrivateIPv4() []netip.Addr {
	var out []netip.Addr
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(ipn.IP)
		if !ok {
			continue
		}
		ip = ip.Unmap()
		if ip.Is4() && ip.IsPrivate() {
			out = append(out, ip)
		}
	}
	return out
}

// ssdpAnswers sends the search from every local address and returns the
// LOCATION URLs by the sender's IP. Only an answer whose LOCATION points to
// the sender itself is kept.
func ssdpAnswers(ctx context.Context, sd ssdpSeams) map[string]string {
	target := sd.target
	if target == "" {
		target = ssdpGroup
	}
	locals := localPrivateIPv4
	if sd.locals != nil {
		locals = sd.locals
	}
	dst, err := net.ResolveUDPAddr("udp4", target)
	if err != nil {
		return nil
	}
	var mu sync.Mutex
	found := map[string]string{}
	var wg sync.WaitGroup
	for _, local := range locals() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: local.AsSlice()})
			if err != nil {
				return
			}
			defer pc.Close()
			deadline := time.Now().Add(ssdpListen)
			if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
				deadline = d
			}
			_ = pc.SetDeadline(deadline)
			for _, st := range []string{"urn:schemas-upnp-org:device:MediaRenderer:1", "upnp:rootdevice"} {
				msg := "M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 2\r\nST: " + st + "\r\n\r\n"
				_, _ = pc.WriteToUDP([]byte(msg), dst)
			}
			buf := make([]byte, 2048)
			for {
				n, from, err := pc.ReadFromUDP(buf)
				if err != nil {
					return // deadline
				}
				loc := headerValue(string(buf[:n]), "location")
				ip, ok := netip.AddrFromSlice(from.IP)
				if loc == "" || !ok {
					continue
				}
				ip = ip.Unmap()
				u, err := url.Parse(loc)
				if err != nil || (u.Scheme != "http") || u.Hostname() != ip.String() || validHost(ip.String()) != nil {
					continue
				}
				mu.Lock()
				if len(found) < maxSSDPAnswers {
					found[ip.String()] = loc
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return found
}

func headerValue(msg, name string) string {
	for _, line := range strings.Split(msg, "\r\n") {
		k, v, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(k), name) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// deviceDescription reads manufacturer, friendly name and model from the
// UPnP device description.
func deviceDescription(ctx context.Context, loc string) (manufacturer, name, model string, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, descTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, loc, nil)
	if err != nil {
		return
	}
	hc := &http.Client{
		Transport:     &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: time.Second, Control: onlyLocal}).DialContext},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer hc.CloseIdleConnections()
	resp, err := hc.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	var d struct {
		Device struct {
			FriendlyName string `xml:"friendlyName"`
			Manufacturer string `xml:"manufacturer"`
			ModelName    string `xml:"modelName"`
		} `xml:"device"`
	}
	dec := xml.NewDecoder(io.LimitReader(resp.Body, maxDescBytes))
	dec.Strict = false
	if err := dec.Decode(&d); err != nil {
		return
	}
	return d.Device.Manufacturer, clean(d.Device.FriendlyName, 64), clean(d.Device.ModelName, 64), true
}

func isPhilips(manufacturer string) bool {
	m := strings.ToLower(manufacturer)
	return strings.Contains(m, "philips") || strings.Contains(m, "tp vision") || strings.Contains(m, "tpvision")
}

// discoverTVs finds Philips TVs with a JointSpace API in the local networks,
// sorted by name, then address.
func discoverTVs(ctx context.Context, sd ssdpSeams, ports portPair) []foundTV {
	answers := ssdpAnswers(ctx, sd)
	var (
		mu  sync.Mutex
		out []foundTV
		wg  sync.WaitGroup
	)
	for host, loc := range answers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			man, name, model, ok := deviceDescription(ctx, loc)
			if !ok || !isPhilips(man) {
				return
			}
			pr, err := probeTV(ctx, host, ports)
			if err != nil {
				return
			}
			if pr.Sys.Name != "" {
				name = pr.Sys.Name
			}
			if pr.Sys.Model != "" {
				model = pr.Sys.Model
			}
			mu.Lock()
			out = append(out, foundTV{Host: host, Name: name, Model: model, Probe: pr})
			mu.Unlock()
		}()
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a != b {
			return a < b
		}
		return out[i].Host < out[j].Host
	})
	return out
}
