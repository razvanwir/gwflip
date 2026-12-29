package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var (
	routeA = Route{Gateway: "192.0.2.1", Interface: "eth0", Metric: 100}
	routeB = Route{Gateway: "198.51.100.1", Interface: "wlan0", Metric: 600}
)

func TestDetectorInitialThenChangeOnly(t *testing.T) {
	d := newDetector(3, 5*time.Minute)
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	events := d.observe(routeA, t0)
	if len(events) != 1 || events[0].Type != "initial" {
		t.Fatalf("first observe: %+v", events)
	}
	if events := d.observe(routeA, t0.Add(time.Minute)); len(events) != 0 {
		t.Fatalf("same route should emit nothing, got %+v", events)
	}
	// Metric-only change is not a flip.
	metricOnly := routeA
	metricOnly.Metric = 50
	if events := d.observe(metricOnly, t0.Add(2*time.Minute)); len(events) != 0 {
		t.Fatalf("metric-only change should emit nothing, got %+v", events)
	}
	events = d.observe(routeB, t0.Add(3*time.Minute))
	if len(events) != 1 || events[0].Type != "change" ||
		events[0].Gateway != routeB.Gateway || events[0].PreviousGateway != routeA.Gateway {
		t.Fatalf("change event: %+v", events)
	}
}

func TestDetectorFlipAlert(t *testing.T) {
	d := newDetector(3, 5*time.Minute)
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	d.observe(routeA, t0)
	var last []Event
	for i, r := range []Route{routeB, routeA, routeB} {
		last = d.observe(r, t0.Add(time.Duration(i+1)*time.Minute))
	}
	if len(last) != 2 || last[1].Type != "alert" || last[1].ChangesInWindow != 3 {
		t.Fatalf("third flip inside window should alert, got %+v", last)
	}
}

func TestDetectorFlipWindowExpiry(t *testing.T) {
	d := newDetector(3, 5*time.Minute)
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	d.observe(routeA, t0)
	d.observe(routeB, t0.Add(time.Minute))
	d.observe(routeA, t0.Add(2*time.Minute))
	// Third change is 10 minutes after the first: window holds only it.
	events := d.observe(routeB, t0.Add(11*time.Minute))
	if len(events) != 1 || events[0].Type != "change" {
		t.Fatalf("expired window should not alert, got %+v", events)
	}
}

func TestRunWatchEmitsChangesAndErrors(t *testing.T) {
	readings := []struct {
		r   Route
		err error
	}{
		{routeA, nil},
		{routeA, nil},
		{Route{}, errors.New("no default route found")},
		{routeB, nil},
	}
	i := 0
	source := func() (Route, error) {
		if i >= len(readings) {
			return routeB, nil
		}
		reading := readings[i]
		i++
		return reading.r, reading.err
	}
	var events []Event
	sink := func(ev Event) error { events = append(events, ev); return nil }
	err := runWatch(context.Background(), source, 5*time.Millisecond, 60*time.Millisecond, newDetector(3, time.Minute), sink)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, ev := range events {
		types = append(types, ev.Type)
	}
	want := "initial,error,change"
	if strings.Join(types, ",") != want {
		t.Fatalf("event types %v, want %s", types, want)
	}
}

func TestLogRoundTripAndReport(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	events := []Event{
		{Timestamp: t0, Type: "initial", Gateway: routeA.Gateway, Interface: routeA.Interface, Metric: 100},
		{Timestamp: t0.Add(10 * time.Minute), Type: "change", Gateway: routeB.Gateway, Interface: routeB.Interface,
			PreviousGateway: routeA.Gateway, PreviousInterface: routeA.Interface, Metric: 600},
		{Timestamp: t0.Add(12 * time.Minute), Type: "alert", Gateway: routeB.Gateway, Interface: routeB.Interface,
			ChangesInWindow: 3, Window: "5m0s", Message: "gateway flipped 3 times in 5m0s"},
	}
	for _, format := range []string{"jsonl", "text"} {
		var buf bytes.Buffer
		for _, ev := range events {
			if err := writeEvent(&buf, ev, format); err != nil {
				t.Fatal(err)
			}
		}
		buf.WriteString("garbage line\n")
		parsed, skipped, err := parseLog(&buf)
		if err != nil {
			t.Fatal(err)
		}
		if len(parsed) != 3 || skipped != 1 {
			t.Fatalf("%s: parsed %d skipped %d, want 3/1", format, len(parsed), skipped)
		}
		if parsed[1].Gateway != routeB.Gateway || parsed[1].PreviousGateway != routeA.Gateway {
			t.Fatalf("%s: change event mangled: %+v", format, parsed[1])
		}
		var out bytes.Buffer
		report(&out, parsed, skipped)
		text := out.String()
		for _, want := range []string{"events: 3 (changes: 1, alerts: 1, errors: 0)",
			"last gateway: 198.51.100.1 via wlan0", "192.0.2.1", "active=10m0s"} {
			if !strings.Contains(text, want) {
				t.Fatalf("%s report missing %q:\n%s", format, want, text)
			}
		}
	}
}

func TestDetectorAlertsDisabledDoesNotTrackChanges(t *testing.T) {
	d := newDetector(0, 5*time.Minute)
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	d.observe(routeA, t0)
	for i := 1; i <= 100; i++ {
		route := routeB
		if i%2 == 0 {
			route = routeA
		}
		events := d.observe(route, t0.Add(time.Duration(i)*time.Second))
		if len(events) != 1 || events[0].Type != "change" {
			t.Fatalf("flip %d: %+v, want one change and no alert", i, events)
		}
	}
	if len(d.changes) != 0 {
		t.Fatalf("disabled detector tracked %d change timestamps, want 0", len(d.changes))
	}
}

func TestDetectorAlertFiresOncePerThresholdCrossing(t *testing.T) {
	d := newDetector(3, 5*time.Minute)
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	d.observe(routeA, t0)
	alerts := 0
	for i, r := range []Route{routeB, routeA, routeB, routeA, routeB} {
		for _, ev := range d.observe(r, t0.Add(time.Duration(i+1)*time.Minute)) {
			if ev.Type == "alert" {
				alerts++
			}
		}
	}
	if alerts != 1 {
		t.Fatalf("alerts = %d, want exactly 1 for one hot window", alerts)
	}
}

func TestRunWatchDedupesConsecutiveErrors(t *testing.T) {
	calls := 0
	source := func() (Route, error) {
		calls++
		if calls <= 4 {
			return Route{}, errors.New("no default route found")
		}
		return routeA, nil
	}
	var events []Event
	sink := func(ev Event) error { events = append(events, ev); return nil }
	err := runWatch(context.Background(), source, 5*time.Millisecond, 60*time.Millisecond, newDetector(3, time.Minute), sink)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, ev := range events {
		types = append(types, ev.Type)
	}
	if strings.Join(types, ",") != "error,initial" {
		t.Fatalf("event types %v, want [error initial]", types)
	}
}

func TestRunRejectsBadWatchAndExtraArgs(t *testing.T) {
	var out, errOut bytes.Buffer
	for _, argv := range [][]string{
		{"watch", "--duration", "-5s"},
		{"watch", "--flip-window", "-1s"},
		{"watch", "--interval", "0s"},
		{"once", "extra"},
		{"report", "--log", "x.jsonl", "extra"},
	} {
		if err := run(argv, &out, &errOut); err == nil {
			t.Fatalf("run(%v) should error", argv)
		}
	}
}

func TestDetectorClassicToSplitDefaultFlip(t *testing.T) {
	d := newDetector(3, 5*time.Minute)
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	classic := Route{Gateway: "192.0.2.1", Interface: "eth0", Metric: 100}
	// Same gateway/interface, only the route shape changes (VPN up):
	// that is still a change, not silence.
	split := classic
	split.SplitDefault = true

	events := d.observe(classic, t0)
	if len(events) != 1 || events[0].Type != "initial" || events[0].SplitDefault {
		t.Fatalf("initial: %+v", events)
	}
	if strings.Contains(events[0].Text(), "split_default") {
		t.Fatalf("classic initial line should not mention split_default: %s", events[0].Text())
	}
	events = d.observe(split, t0.Add(time.Minute))
	if len(events) != 1 || events[0].Type != "change" ||
		!events[0].SplitDefault || events[0].PreviousSplitDefault {
		t.Fatalf("classic->split should be a change: %+v", events)
	}
	if !strings.Contains(events[0].Text(), "split_default=true") {
		t.Fatalf("split change line missing split_default=true: %s", events[0].Text())
	}
	// And back: split -> classic is a change too.
	events = d.observe(classic, t0.Add(2*time.Minute))
	if len(events) != 1 || events[0].Type != "change" ||
		events[0].SplitDefault || !events[0].PreviousSplitDefault {
		t.Fatalf("split->classic should be a change: %+v", events)
	}
	if !strings.Contains(events[0].Text(), "previous_split_default=true") {
		t.Fatalf("change line missing previous_split_default=true: %s", events[0].Text())
	}
	// Text round-trip keeps the split flags for report.
	parsed, ok := parseTextEvent(events[0].Text())
	if !ok || parsed.SplitDefault || !parsed.PreviousSplitDefault {
		t.Fatalf("text round-trip lost split flags: %+v ok=%v", parsed, ok)
	}
}
