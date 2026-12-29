package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// 192.0.2.1 in little-endian hex: 01 02 00 C0 -> "010200C0"
// 198.51.100.1 -> 01 64 33 C6 -> "016433C6"
const procNetRouteFixture = `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth0	000200C0	00000000	0001	0	0	100	00FFFFFF	0	0	0
wlan0	00000000	016433C6	0003	0	0	600	00000000	0	0	0
eth0	00000000	010200C0	0003	0	0	100	00000000	0	0	0
`

func TestParseProcNetRoutePicksLowestMetricDefault(t *testing.T) {
	r, err := parseProcNetRoute(procNetRouteFixture)
	if err != nil {
		t.Fatal(err)
	}
	if r.Gateway != "192.0.2.1" || r.Interface != "eth0" || r.Metric != 100 {
		t.Fatalf("got %+v, want gateway 192.0.2.1 via eth0 metric 100", r)
	}
}

func TestParseProcNetRouteNoDefault(t *testing.T) {
	content := "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n" +
		"eth0\t000200C0\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n"
	if _, err := parseProcNetRoute(content); err != ErrNoDefaultRoute {
		t.Fatalf("got err %v, want ErrNoDefaultRoute", err)
	}
}

func TestParseProcNetRouteSkipsDownInterface(t *testing.T) {
	// Flags 0002 = gateway but not up; the up route must win.
	content := "Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\n" +
		"eth0 00000000 010200C0 0002 0 0 10 00000000 0 0 0\n" +
		"wlan0 00000000 016433C6 0003 0 0 600 00000000 0 0 0\n"
	r, err := parseProcNetRoute(content)
	if err != nil {
		t.Fatal(err)
	}
	if r.Interface != "wlan0" || r.Gateway != "198.51.100.1" {
		t.Fatalf("got %+v, want wlan0 / 198.51.100.1", r)
	}
}

const routePrintFixture = `
IPv4 Route Table
===========================================================================
Active Routes:
Network Destination        Netmask          Gateway       Interface  Metric
          0.0.0.0          0.0.0.0      198.51.100.1    198.51.100.10     35
          0.0.0.0          0.0.0.0        192.0.2.1       192.0.2.10     25
        192.0.2.0    255.255.255.0         On-link        192.0.2.10    281
        127.0.0.0        255.0.0.0         On-link         127.0.0.1    331
===========================================================================
Persistent Routes:
  None
`

func TestParseWindowsRoutePrint(t *testing.T) {
	r, err := parseWindowsRoutePrint(routePrintFixture)
	if err != nil {
		t.Fatal(err)
	}
	if r.Gateway != "192.0.2.1" || r.Interface != "192.0.2.10" || r.Metric != 25 {
		t.Fatalf("got %+v, want 192.0.2.1 via 192.0.2.10 metric 25", r)
	}
}

const ipconfigFixture = `
Windows IP Configuration


Ethernet adapter Ethernet:

   Connection-specific DNS Suffix  . : example
   IPv4 Address. . . . . . . . . . . : 192.0.2.10(Preferred)
   Subnet Mask . . . . . . . . . . . : 255.255.255.0
   Default Gateway . . . . . . . . . : 192.0.2.1

Wireless LAN adapter Wi-Fi:

   IPv4 Address. . . . . . . . . . . : 198.51.100.10(Preferred)
   Subnet Mask . . . . . . . . . . . : 255.255.255.0
   Default Gateway . . . . . . . . . : 198.51.100.1
`

func TestRouteFromIPConfig(t *testing.T) {
	r, err := routeFromIPConfig(ipconfigFixture)
	if err != nil {
		t.Fatal(err)
	}
	if r.Gateway != "192.0.2.1" || r.Interface != "Ethernet" {
		t.Fatalf("got %+v, want 192.0.2.1 via Ethernet", r)
	}
}

func TestNameWindowsInterface(t *testing.T) {
	r := nameWindowsInterface(Route{Gateway: "198.51.100.1", Interface: "198.51.100.10", Metric: 35}, ipconfigFixture)
	if r.Interface != "Wi-Fi" {
		t.Fatalf("got interface %q, want Wi-Fi", r.Interface)
	}
	// Unknown interface IP stays as-is.
	r = nameWindowsInterface(Route{Gateway: "203.0.113.1", Interface: "203.0.113.10"}, ipconfigFixture)
	if r.Interface != "203.0.113.10" {
		t.Fatalf("got interface %q, want unchanged IP", r.Interface)
	}
}

// Split-default fixtures: 203.0.113.1 in little-endian hex is
// 01 71 00 CB -> "017100CB". The /1 mask 128.0.0.0 is "00000080",
// and the 128.0.0.0 destination is also "00000080".
const procSplitDefaultFixture = `Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT
tun0 00000000 017100CB 0003 0 0 0 00000080 0 0 0
tun0 00000080 017100CB 0003 0 0 50 00000080 0 0 0
`

func TestParseProcNetRouteSplitDefaultPair(t *testing.T) {
	r, err := parseProcNetRoute(procSplitDefaultFixture)
	if err != nil {
		t.Fatal(err)
	}
	// Metric is the higher of the two halves (0 and 50).
	if r.Gateway != "203.0.113.1" || r.Interface != "tun0" || r.Metric != 50 || !r.SplitDefault {
		t.Fatalf("got %+v, want split-default 203.0.113.1 via tun0 metric 50", r)
	}
}

func TestParseProcNetRouteSingleSplitHalfIsNotDefault(t *testing.T) {
	for _, content := range []string{
		// Only 0.0.0.0/1.
		"Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\n" +
			"tun0 00000000 017100CB 0003 0 0 0 00000080 0 0 0\n",
		// Only 128.0.0.0/1.
		"Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\n" +
			"tun0 00000080 017100CB 0003 0 0 0 00000080 0 0 0\n",
		// Both halves, but different gateways: not one default route.
		"Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\n" +
			"tun0 00000000 017100CB 0003 0 0 0 00000080 0 0 0\n" +
			"tun0 00000080 010200C0 0003 0 0 0 00000080 0 0 0\n",
		// Both halves, same gateway, different interfaces.
		"Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\n" +
			"tun0 00000000 017100CB 0003 0 0 0 00000080 0 0 0\n" +
			"eth0 00000080 017100CB 0003 0 0 0 00000080 0 0 0\n",
	} {
		if _, err := parseProcNetRoute(content); err != ErrNoDefaultRoute {
			t.Fatalf("content %q: got err %v, want ErrNoDefaultRoute", content, err)
		}
	}
}

func TestParseProcNetRouteSplitDefaultBeatsClassic(t *testing.T) {
	// Classic default has the lower metric, but /1 is a longer prefix
	// match than /0, so traffic follows the split pair (VPN style).
	content := "Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\n" +
		"eth0 00000000 010200C0 0003 0 0 10 00000000 0 0 0\n" +
		"tun0 00000000 017100CB 0003 0 0 600 00000080 0 0 0\n" +
		"tun0 00000080 017100CB 0003 0 0 600 00000080 0 0 0\n"
	r, err := parseProcNetRoute(content)
	if err != nil {
		t.Fatal(err)
	}
	if !r.SplitDefault || r.Gateway != "203.0.113.1" || r.Interface != "tun0" {
		t.Fatalf("got %+v, want split-default via tun0", r)
	}
	// A lone half next to a classic default: classic still wins.
	content = "Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\n" +
		"eth0 00000000 010200C0 0003 0 0 10 00000000 0 0 0\n" +
		"tun0 00000000 017100CB 0003 0 0 0 00000080 0 0 0\n"
	r, err = parseProcNetRoute(content)
	if err != nil {
		t.Fatal(err)
	}
	if r.SplitDefault || r.Gateway != "192.0.2.1" || r.Interface != "eth0" {
		t.Fatalf("got %+v, want classic default via eth0", r)
	}
}

func TestParseWindowsRoutePrintSplitDefault(t *testing.T) {
	content := `
IPv4 Route Table
===========================================================================
Active Routes:
Network Destination        Netmask          Gateway       Interface  Metric
          0.0.0.0          0.0.0.0        192.0.2.1       192.0.2.10     25
          0.0.0.0        128.0.0.0      203.0.113.1     203.0.113.10     35
        128.0.0.0        128.0.0.0      203.0.113.1     203.0.113.10     35
===========================================================================
`
	r, err := parseWindowsRoutePrint(content)
	if err != nil {
		t.Fatal(err)
	}
	if !r.SplitDefault || r.Gateway != "203.0.113.1" || r.Interface != "203.0.113.10" || r.Metric != 35 {
		t.Fatalf("got %+v, want split-default 203.0.113.1 via 203.0.113.10 metric 35", r)
	}

	// One half alone is not a default route.
	single := "Network Destination Netmask Gateway Interface Metric\n" +
		"0.0.0.0 128.0.0.0 203.0.113.1 203.0.113.10 35\n"
	if _, err := parseWindowsRoutePrint(single); err != ErrNoDefaultRoute {
		t.Fatalf("single half: got err %v, want ErrNoDefaultRoute", err)
	}
}

func TestRouteJSONSplitDefaultOmittedForClassic(t *testing.T) {
	classic, err := json.Marshal(Route{Gateway: "192.0.2.1", Interface: "eth0", Metric: 100})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(classic), "split_default") {
		t.Fatalf("classic route JSON should be unchanged, got %s", classic)
	}
	split, err := json.Marshal(Route{Gateway: "203.0.113.1", Interface: "tun0", Metric: 0, SplitDefault: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(split), `"split_default":true`) {
		t.Fatalf("split route JSON missing split_default, got %s", split)
	}
}
