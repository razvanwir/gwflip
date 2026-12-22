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
	Metric    int    `json:"metric,omitempty"`
}

// Same reports whether two routes point at the same gateway/interface.
// Metric changes alone are not a flip.
func (r Route) Same(other Route) bool {
	return r.Gateway == other.Gateway && r.Interface == other.Interface
}

var ErrNoDefaultRoute = errors.New("no default route found")

// parseProcNetRoute parses Linux /proc/net/route content and returns the
// default route (destination 0.0.0.0, mask 0.0.0.0) with the lowest metric.
//
// Format (tab/space separated):
//
//	Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT
//	eth0  00000000    0102A8C0 0003  0      0   100    00000000 ...
//
// Addresses are hex, little-endian: 0102A8C0 -> 192.168.2.1.
func parseProcNetRoute(content string) (Route, error) {
	var defaults []Route
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 8 || fields[0] == "Iface" {
			continue
		}
		iface, dest, gwHex, flagsHex, metricStr, mask := fields[0], fields[1], fields[2], fields[3], fields[6], fields[7]
		if dest != "00000000" || mask != "00000000" {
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
		defaults = append(defaults, Route{Gateway: gw, Interface: iface, Metric: metric})
	}
	if len(defaults) == 0 {
		return Route{}, ErrNoDefaultRoute
	}
	// Prefer a real gateway over an on-link default, then lowest metric.
	sort.SliceStable(defaults, func(i, j int) bool {
		iGW, jGW := defaults[i].Gateway != "0.0.0.0", defaults[j].Gateway != "0.0.0.0"
		if iGW != jGW {
			return iGW
		}
		return defaults[i].Metric < defaults[j].Metric
	})
	return defaults[0], nil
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
// default route (0.0.0.0 / 0.0.0.0) with the lowest metric. The Interface
// column holds the local IPv4 address of the outgoing adapter, not its name.
func parseWindowsRoutePrint(content string) (Route, error) {
	var defaults []Route
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		dest, mask, gw, ifaceIP, metricStr := fields[0], fields[1], fields[2], fields[3], fields[4]
		if dest != "0.0.0.0" || mask != "0.0.0.0" {
			continue
		}
		if net.ParseIP(gw) == nil || net.ParseIP(ifaceIP) == nil {
			continue
		}
		metric, err := strconv.Atoi(metricStr)
		if err != nil {
			metric = 0
		}
		defaults = append(defaults, Route{Gateway: gw, Interface: ifaceIP, Metric: metric})
	}
	if len(defaults) == 0 {
		return Route{}, ErrNoDefaultRoute
	}
	sort.SliceStable(defaults, func(i, j int) bool { return defaults[i].Metric < defaults[j].Metric })
	return defaults[0], nil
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
