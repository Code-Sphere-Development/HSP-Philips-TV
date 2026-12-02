package main

import (
	"errors"
	"net/netip"
	"strings"
)

// validHost accepts what can be the address of a TV in the LAN: a private,
// loopback or link-local IP address or a host name. Schemes, ports, paths and
// credentials are not accepted: the plugin builds the URL itself.
func validHost(h string) error {
	if h == "" || len(h) > 253 {
		return errors.New("empty or too long")
	}
	if a, err := netip.ParseAddr(h); err == nil {
		if a.Zone() != "" || !(a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast()) {
			return errors.New("not an address of the local network")
		}
		return nil
	}
	for _, l := range strings.Split(h, ".") {
		if l == "" || len(l) > 63 || strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") {
			return errors.New("not a host name")
		}
		for _, r := range l {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
				return errors.New("not a host name")
			}
		}
	}
	return nil
}
