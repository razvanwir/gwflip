package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

// Event is one line of the gwflip log.
type Event struct {
	Timestamp         time.Time `json:"timestamp"`
	Type              string    `json:"type"` // initial | change | alert | error
	Gateway           string    `json:"gateway,omitempty"`
	Interface         string    `json:"interface,omitempty"`
	PreviousGateway   string    `json:"previous_gateway,omitempty"`
	PreviousInterface string    `json:"previous_interface,omitempty"`
	Metric            int       `json:"metric,omitempty"`
	ChangesInWindow   int       `json:"changes_in_window,omitempty"`
	Window            string    `json:"window,omitempty"`
	Message           string    `json:"message,omitempty"`
}

// Text renders the event as one human-readable log line.
func (e Event) Text() string {
	ts := e.Timestamp.Format(time.RFC3339)
	switch e.Type {
	case "initial":
		return fmt.Sprintf("%s initial gateway=%s interface=%s metric=%d", ts, e.Gateway, e.Interface, e.Metric)
	case "change":
		return fmt.Sprintf("%s change gateway=%s interface=%s previous_gateway=%s previous_interface=%s metric=%d",
			ts, e.Gateway, e.Interface, e.PreviousGateway, e.PreviousInterface, e.Metric)
	case "alert":
		return fmt.Sprintf("%s alert gateway=%s interface=%s changes_in_window=%d window=%s message=%q",
			ts, e.Gateway, e.Interface, e.ChangesInWindow, e.Window, e.Message)
	case "error":
		return fmt.Sprintf("%s error message=%q", ts, e.Message)
	default:
		return fmt.Sprintf("%s %s gateway=%s interface=%s", ts, e.Type, e.Gateway, e.Interface)
	}
}

// detector turns a stream of route readings into events and spots
// repeated flips: flipCount changes inside flipWindow raise an alert.
type detector struct {
	flipCount  int
	flipWindow time.Duration
	last       *Route
	changes    []time.Time // timestamps of recent changes, oldest first
}

func newDetector(flipCount int, flipWindow time.Duration) *detector {
	return &detector{flipCount: flipCount, flipWindow: flipWindow}
}

// observe feeds one reading. It returns the events to log (0, 1 or 2:
// a change, plus an alert when the flip threshold is hit).
func (d *detector) observe(r Route, now time.Time) []Event {
	if d.last == nil {
		d.last = &r
		return []Event{{Timestamp: now, Type: "initial", Gateway: r.Gateway, Interface: r.Interface, Metric: r.Metric}}
	}
	if r.Same(*d.last) {
		return nil
	}
	prev := *d.last
	d.last = &r
	events := []Event{{
		Timestamp: now, Type: "change",
		Gateway: r.Gateway, Interface: r.Interface, Metric: r.Metric,
		PreviousGateway: prev.Gateway, PreviousInterface: prev.Interface,
	}}

	d.changes = append(d.changes, now)
	cutoff := now.Add(-d.flipWindow)
	kept := d.changes[:0]
	for _, t := range d.changes {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	d.changes = kept
	if d.flipCount > 0 && len(d.changes) >= d.flipCount {
		events = append(events, Event{
			Timestamp: now, Type: "alert",
			Gateway: r.Gateway, Interface: r.Interface,
			ChangesInWindow: len(d.changes), Window: d.flipWindow.String(),
			Message: fmt.Sprintf("gateway flipped %d times in %s", len(d.changes), d.flipWindow),
		})
	}
	return events
}

type routeSource func() (Route, error)
type eventSink func(Event) error

// runWatch polls source every interval until duration elapses (duration
// <= 0 means run until ctx is cancelled). Only the initial route, changes,
// alerts and read errors are emitted.
func runWatch(ctx context.Context, source routeSource, interval, duration time.Duration, det *detector, sink eventSink) error {
	if interval <= 0 {
		return fmt.Errorf("interval must be positive, got %s", interval)
	}
	deadlineCtx := ctx
	if duration > 0 {
		var cancel context.CancelFunc
		deadlineCtx, cancel = context.WithTimeout(ctx, duration)
		defer cancel()
	}

	poll := func() error {
		r, err := source()
		now := time.Now().UTC()
		if err != nil {
			return sink(Event{Timestamp: now, Type: "error", Message: err.Error()})
		}
		for _, ev := range det.observe(r, now) {
			if err := sink(ev); err != nil {
				return err
			}
		}
		return nil
	}

	if err := poll(); err != nil {
		return err
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-deadlineCtx.Done():
			return nil
		case <-ticker.C:
			if err := poll(); err != nil {
				return err
			}
		}
	}
}

// writeEvent writes one event in text or jsonl format.
func writeEvent(w io.Writer, e Event, format string) error {
	if format == "jsonl" || format == "json" {
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(w, string(data))
		return err
	}
	_, err := fmt.Fprintln(w, e.Text())
	return err
}

// parseLog reads a gwflip log. JSONL lines are parsed as JSON; text lines
// (the format writeEvent produces) are parsed back field by field.
// Unparseable lines are counted, not fatal.
func parseLog(r io.Reader) (events []Event, skipped int, err error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "{") {
			var ev Event
			if jsonErr := json.Unmarshal([]byte(line), &ev); jsonErr != nil {
				skipped++
				continue
			}
			events = append(events, ev)
			continue
		}
		ev, ok := parseTextEvent(line)
		if !ok {
			skipped++
			continue
		}
		events = append(events, ev)
	}
	return events, skipped, scanner.Err()
}

func parseTextEvent(line string) (Event, bool) {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return Event{}, false
	}
	ts, err := time.Parse(time.RFC3339, fields[0])
	if err != nil {
		return Event{}, false
	}
	ev := Event{Timestamp: ts, Type: fields[1]}
	for _, f := range fields[2:] {
		key, value, ok := strings.Cut(f, "=")
		if !ok {
			continue
		}
		value = strings.Trim(value, `"`)
		switch key {
		case "gateway":
			ev.Gateway = value
		case "interface":
			ev.Interface = value
		case "previous_gateway":
			ev.PreviousGateway = value
		case "previous_interface":
			ev.PreviousInterface = value
		case "window":
			ev.Window = value
		}
	}
	return ev, true
}

// report summarises a parsed log for --report.
func report(w io.Writer, events []Event, skipped int) {
	if len(events) == 0 {
		fmt.Fprintln(w, "no events in log")
		if skipped > 0 {
			fmt.Fprintf(w, "skipped lines: %d\n", skipped)
		}
		return
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].Timestamp.Before(events[j].Timestamp) })

	var changes, alerts, errs int
	gatewayUse := map[string]time.Duration{}
	gatewaySeen := map[string]int{}
	var current *Event
	for i := range events {
		ev := &events[i]
		switch ev.Type {
		case "change":
			changes++
		case "alert":
			alerts++
		case "error":
			errs++
		}
		if ev.Type == "initial" || ev.Type == "change" {
			if current != nil {
				gatewayUse[current.Gateway] += ev.Timestamp.Sub(current.Timestamp)
			}
			gatewaySeen[ev.Gateway]++
			current = ev
		}
	}
	first, last := events[0], events[len(events)-1]
	fmt.Fprintf(w, "events: %d (changes: %d, alerts: %d, errors: %d)\n", len(events), changes, alerts, errs)
	fmt.Fprintf(w, "period: %s -> %s (%s)\n",
		first.Timestamp.Format(time.RFC3339), last.Timestamp.Format(time.RFC3339),
		last.Timestamp.Sub(first.Timestamp).Round(time.Second))
	if current != nil {
		fmt.Fprintf(w, "last gateway: %s via %s\n", current.Gateway, current.Interface)
	}
	gateways := make([]string, 0, len(gatewaySeen))
	for gw := range gatewaySeen {
		gateways = append(gateways, gw)
	}
	sort.Strings(gateways)
	fmt.Fprintln(w, "gateways seen:")
	for _, gw := range gateways {
		fmt.Fprintf(w, "  %s  periods=%d  active=%s\n", gw, gatewaySeen[gw], gatewayUse[gw].Round(time.Second))
	}
	if skipped > 0 {
		fmt.Fprintf(w, "skipped lines: %d\n", skipped)
	}
}
