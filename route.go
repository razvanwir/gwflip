package main

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
)

// Route is the current default route: where traffic leaves the machine.
type Route struct {
	Gateway   string `json:"gateway"`
	Interface string `json:"interface"`
	Metric    int    `json:"metric"`
	// SplitDefault is true when the default is the VPN-style pair
	// 0.0.0.0/1 + 128.0.0.0/1 instead of a classic 0.0.0.0/0.
	// Omitted from JSON for a classic default, so existing output
	// for that case is unchanged.
	SplitDefault bool `json:"split_default,omitempty"`
}

// Same reports whether two routes point at the same gateway/interface.
// Metric changes alone are not a flip, but classic <-> split-default
// is: the traffic path changed even if gateway/interface did not.
func (r Route) Same(other Route) bool {
	return r.Gateway == other.Gateway && r.Interface == other.Interface &&
		r.SplitDefault == other.SplitDefault
}

// routeEntry is one parsed route that can take part in the default:
// a classic 0.0.0.0/0, or one half of a split-default pair.
type routeEntry struct {
	route Route
	half  int // 0 = classic /0, 1 = 0.0.0.0/1, 2 = 128.0.0.0/1
}

// resolveDefault picks the effective default route from parsed entries.
//
// A split-default pair counts only when both halves share the same
// gateway and interface; a lone half is not a default route. When a
// complete pair and a classic 0.0.0.0/0 coexist, the pair wins
// regardless of metric, as in real routing: /1 is a longer prefix
// match than /0, so traffic follows the pair. Metric (after preferring
// a real gateway over an on-link route) decides only between
// candidates of the same kind. A pair's reported metric is the higher
// of its two halves.
func resolveDefault(entries []routeEntry) (Route, error) {
	var candidates []Route
	type pair struct{ low, high *Route }
	pairs := map[string]*pair{}
	var pairOrder []string
	for _, e := range entries {
		if e.half == 0 {
			candidates = append(candidates, e.route)
			continue
		}
		key := e.route.Gateway + "\x00" + e.route.Interface
		p, ok := pairs[key]
		if !ok {
			p = &pair{}
			pairs[key] = p
			pairOrder = append(pairOrder, key)
		}
		slot := &p.low
		if e.half == 2 {
			slot = &p.high
		}
		if *slot == nil || e.route.Metric < (*slot).Metric {
			r := e.route
			*slot = &r
		}
	}
	for _, key := range pairOrder {
		p := pairs[key]
		if p.low == nil || p.high == nil {
			continue // one half alone is not a complete default
		}
		r := *p.low
		r.SplitDefault = true
		if p.high.Metric > r.Metric {
			r.Metric = p.high.Metric
		}
		candidates = append(candidates, r)
	}
	if len(candidates) == 0 {
		return Route{}, ErrNoDefaultRoute
	}
	// Split-default first (longer prefix), then a real gateway over
	// an on-link default, then lowest metric. Stable, so equal
	// candidates keep table order.
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].SplitDefault != candidates[j].SplitDefault {
			return candidates[i].SplitDefault
		}
		iGW, jGW := candidates[i].Gateway != "0.0.0.0", candidates[j].Gateway != "0.0.0.0"
		if iGW != jGW {
			return iGW
		}
		return candidates[i].Metric < candidates[j].Metric
	})
	return candidates[0], nil
}

var ErrNoDefaultRoute = errors.New("no default route found")

// parseProcNetRoute parses Linux /proc/net/route content and returns the
// effective default route: a classic 0.0.0.0/0, or a complete
// split-default pair 0.0.0.0/1 + 128.0.0.0/1 (see resolveDefault).
//
// Format (tab/space separated):
//
//	Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT
//	eth0  00000000    010200C0 0003  0      0   100    00000000 ...
//
// Addresses are hex, little-endian: 010200C0 -> 192.0.2.1.
func parseProcNetRoute(content string) (Route, error) {
	var entries []routeEntry
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 8 || fields[0] == "Iface" {
			continue
		}
		iface, dest, gwHex, flagsHex, metricStr, mask := fields[0], fields[1], fields[2], fields[3], fields[6], fields[7]
		// Addresses/masks are little-endian hex: 128.0.0.0 is
		// "00000080", so the /1 mask is "00000080" too.
		half := -1
		switch {
		case dest == "00000000" && mask == "00000000":
			half = 0 // 0.0.0.0/0
		case dest == "00000000" && mask == "00000080":
			half = 1 // 0.0.0.0/1
		case dest == "00000080" && mask == "00000080":
			half = 2 // 128.0.0.0/1
		default:
			continue
		}
		flags, err := strconv.ParseUint(flagsHex, 16, 32)
		if err != nil || flags&0x1 == 0 { // RTF_UP
			continue
		}
		gw, err := decodeHexIPv4(gwHex)
		if err != nil {
			continue
		}
		metric, err := strconv.Atoi(metricStr)
		if err != nil {
			metric = 0
		}
		entries = append(entries, routeEntry{
			route: Route{Gateway: gw, Interface: iface, Metric: metric},
			half:  half,
		})
	}
	return resolveDefault(entries)
}

func decodeHexIPv4(s string) (string, error) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 4 {
		return "", fmt.Errorf("bad hex IPv4 %q", s)
	}
	// /proc/net/route stores the address little-endian.
	return net.IPv4(b[3], b[2], b[1], b[0]).String(), nil
}

// parseWindowsRoutePrint parses `route print -4` output and returns the
// effective default route: a classic 0.0.0.0/0, or a complete
// split-default pair 0.0.0.0/1 + 128.0.0.0/1 (see resolveDefault).
// The Interface column holds the local IPv4 address of the outgoing
// adapter, not its name.
func parseWindowsRoutePrint(content string) (Route, error) {
	var entries []routeEntry
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		dest, mask, gw, ifaceIP, metricStr := fields[0], fields[1], fields[2], fields[3], fields[4]
		half := -1
		switch {
		case dest == "0.0.0.0" && mask == "0.0.0.0":
			half = 0
		case dest == "0.0.0.0" && mask == "128.0.0.0":
			half = 1
		case dest == "128.0.0.0" && mask == "128.0.0.0":
			half = 2
		default:
			continue
		}
		if net.ParseIP(gw) == nil || net.ParseIP(ifaceIP) == nil {
			continue
		}
		metric, err := strconv.Atoi(metricStr)
		if err != nil {
			metric = 0
		}
		entries = append(entries, routeEntry{
			route: Route{Gateway: gw, Interface: ifaceIP, Metric: metric},
			half:  half,
		})
	}
	return resolveDefault(entries)
}

// adapter is one block of `ipconfig` output.
type adapter struct {
	Name    string
	IPv4    string
	Gateway string
}

// parseIPConfig parses `ipconfig` output into adapters. It handles the
// English labels; localized Windows may differ, which is why route print
// is the primary source on Windows and ipconfig only names the adapter.
func parseIPConfig(content string) []adapter {
	var adapters []adapter
	var cur *adapter
	flush := func() {
		if cur != nil && (cur.IPv4 != "" || cur.Gateway != "") {
			adapters = append(adapters, *cur)
		}
		cur = nil
	}
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if strings.HasSuffix(trimmed, ":") && !strings.Contains(trimmed, ". .") && len(line) > 0 && line[0] != ' ' && line[0] != '\t' {
			flush()
			name := strings.TrimSuffix(trimmed, ":")
			// "Ethernet adapter Ethernet:" -> "Ethernet"
			if idx := strings.LastIndex(name, " adapter "); idx >= 0 {
				name = name[idx+len(" adapter "):]
			}
			cur = &adapter{Name: name}
			continue
		}
		if cur == nil || !strings.Contains(line, ":") {
			continue
		}
		label, value, _ := strings.Cut(line, ":")
		label = strings.TrimSpace(strings.TrimRight(label, ". "))
		value = strings.TrimSpace(value)
		// Strip "(Preferred)" and similar suffixes, with or without a space.
		if idx := strings.IndexAny(value, " ("); idx >= 0 {
			value = value[:idx]
		}
		switch {
		case strings.HasPrefix(label, "IPv4 Address"):
			cur.IPv4 = value
		case strings.HasPrefix(label, "Default Gateway"):
			if net.ParseIP(value) != nil {
				cur.Gateway = value
			}
		}
	}
	flush()
	return adapters
}

// routeFromIPConfig picks the first adapter that has a default gateway.
func routeFromIPConfig(content string) (Route, error) {
	for _, a := range parseIPConfig(content) {
		if a.Gateway != "" {
			return Route{Gateway: a.Gateway, Interface: a.Name}, nil
		}
	}
	return Route{}, ErrNoDefaultRoute
}

// nameWindowsInterface replaces the interface IP from route print with the
// adapter name from ipconfig when the local IPv4 matches.
func nameWindowsInterface(r Route, ipconfigOutput string) Route {
	for _, a := range parseIPConfig(ipconfigOutput) {
		if a.IPv4 != "" && a.IPv4 == r.Interface {
			r.Interface = a.Name
			return r
		}
	}
	return r
}
