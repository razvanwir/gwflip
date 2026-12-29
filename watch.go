package main

import (
	"bufio"
	"bytes"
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
	// SplitDefault marks a VPN-style 0.0.0.0/1 + 128.0.0.0/1 default;
	// omitted for a classic 0.0.0.0/0, keeping old log lines unchanged.
	SplitDefault         bool   `json:"split_default,omitempty"`
	PreviousSplitDefault bool   `json:"previous_split_default,omitempty"`
	Metric               int    `json:"metric,omitempty"`
	ChangesInWindow      int    `json:"changes_in_window,omitempty"`
	Window               string `json:"window,omitempty"`
	Message              string `json:"message,omitempty"`
}

// Text renders the event as one human-readable log line.
func (e Event) Text() string {
	ts := e.Timestamp.Format(time.RFC3339)
	// split_default=true is appended only for a split-default route,
	// so classic-default lines keep their exact old shape.
	split := ""
	if e.SplitDefault {
		split = " split_default=true"
	}
	switch e.Type {
	case "initial":
		return fmt.Sprintf("%s initial gateway=%s interface=%s metric=%d%s", ts, e.Gateway, e.Interface, e.Metric, split)
	case "change":
		prevSplit := ""
		if e.PreviousSplitDefault {
			prevSplit = " previous_split_default=true"
		}
		return fmt.Sprintf("%s change gateway=%s interface=%s previous_gateway=%s previous_interface=%s metric=%d%s%s",
			ts, e.Gateway, e.Interface, e.PreviousGateway, e.PreviousInterface, e.Metric, split, prevSplit)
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
		return []Event{{Timestamp: now, Type: "initial", Gateway: r.Gateway, Interface: r.Interface, Metric: r.Metric, SplitDefault: r.SplitDefault}}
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
		SplitDefault: r.SplitDefault, PreviousSplitDefault: prev.SplitDefault,
	}}

	if d.flipCount <= 0 {
		// Alerts disabled: do not track change timestamps at all, so a
		// long watch on a flapping route cannot grow this slice forever.
		return events
	}
	d.changes = append(d.changes, now)
	cutoff := now.Add(-d.flipWindow)
	// Timestamps are appended in order, so prune with a binary search
	// instead of scanning the whole window on every change.
	expired := sort.Search(len(d.changes), func(i int) bool {
		return d.changes[i].After(cutoff)
	})
	if expired > 0 {
		d.changes = append(d.changes[:0], d.changes[expired:]...)
	}
	// Alert once when the threshold is reached, not on every later
	// change while the window stays hot; if the window cools below
	// the threshold and heats up again, that alerts again.
	if len(d.changes) == d.flipCount {
		events = append(events, Event{
			Timestamp: now, Type: "alert",
			Gateway: r.Gateway, Interface: r.Interface, SplitDefault: r.SplitDefault,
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

	lastErr := ""
	poll := func() error {
		r, err := source()
		now := time.Now().UTC()
		if err != nil {
			// Log a route-read failure once, not once per poll: a
			// route that stays gone for an hour at a 5s interval
			// would otherwise bury the log in identical errors.
			if err.Error() == lastErr {
				return nil
			}
			lastErr = err.Error()
			return sink(Event{Timestamp: now, Type: "error", Message: err.Error()})
		}
		lastErr = ""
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
		// Write the bytes as-is; string(data) would copy the whole line.
		if _, err := w.Write(data); err != nil {
			return err
		}
		_, err = w.Write([]byte("\n"))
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
		// Work on the scanner's bytes: no string copy per line, and
		// json.Unmarshal reads the slice directly. Unmarshal copies the
		// strings it keeps, so reusing the scanner buffer is safe.
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if line[0] == '{' {
			var ev Event
			if jsonErr := json.Unmarshal(line, &ev); jsonErr != nil {
				skipped++
				continue
			}
			events = append(events, ev)
			continue
		}
		ev, ok := parseTextEvent(string(line))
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
		case "split_default":
			ev.SplitDefault = value == "true"
		case "previous_split_default":
			ev.PreviousSplitDefault = value == "true"
		case "window":
			ev.Window = value
		}
	}
	return ev, true
}

// gatewaySummary is one gateway's share of a report: how many separate
// periods it was the default, and for how long in total. The final,
// still-open period contributes no active time, since the log does not
// say when it ended.
type gatewaySummary struct {
	Gateway       string `json:"gateway"`
	Periods       int    `json:"periods"`
	ActiveSeconds int64  `json:"active_seconds"`
}

// reportSummary is the structured form of a report, printed by
// `report --format json`. Durations are whole seconds, matching the
// text report.
type reportSummary struct {
	Events          int              `json:"events"`
	Changes         int              `json:"changes"`
	Alerts          int              `json:"alerts"`
	Errors          int              `json:"errors"`
	SkippedLines    int              `json:"skipped_lines"`
	PeriodStart     *time.Time       `json:"period_start,omitempty"`
	PeriodEnd       *time.Time       `json:"period_end,omitempty"`
	DurationSeconds int64            `json:"duration_seconds"`
	LastGateway     string           `json:"last_gateway,omitempty"`
	LastInterface   string           `json:"last_interface,omitempty"`
	Gateways        []gatewaySummary `json:"gateways"`
}

// summarize reduces a parsed log to a reportSummary. Events are sorted
// by timestamp first, so an appended-to log still summarises in order.
func summarize(events []Event, skipped int) reportSummary {
	summary := reportSummary{
		Events:       len(events),
		SkippedLines: skipped,
		Gateways:     []gatewaySummary{},
	}
	if len(events) == 0 {
		return summary
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].Timestamp.Before(events[j].Timestamp) })

	gatewayUse := map[string]time.Duration{}
	gatewaySeen := map[string]int{}
	var current *Event
	for i := range events {
		ev := &events[i]
		switch ev.Type {
		case "change":
			summary.Changes++
		case "alert":
			summary.Alerts++
		case "error":
			summary.Errors++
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
	summary.PeriodStart = &first.Timestamp
	summary.PeriodEnd = &last.Timestamp
	summary.DurationSeconds = int64(last.Timestamp.Sub(first.Timestamp).Round(time.Second) / time.Second)
	if current != nil {
		summary.LastGateway = current.Gateway
		summary.LastInterface = current.Interface
	}
	gateways := make([]string, 0, len(gatewaySeen))
	for gw := range gatewaySeen {
		gateways = append(gateways, gw)
	}
	sort.Strings(gateways)
	for _, gw := range gateways {
		summary.Gateways = append(summary.Gateways, gatewaySummary{
			Gateway:       gw,
			Periods:       gatewaySeen[gw],
			ActiveSeconds: int64(gatewayUse[gw].Round(time.Second) / time.Second),
		})
	}
	return summary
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
	summary := summarize(events, skipped)
	fmt.Fprintf(w, "events: %d (changes: %d, alerts: %d, errors: %d)\n",
		summary.Events, summary.Changes, summary.Alerts, summary.Errors)
	fmt.Fprintf(w, "period: %s -> %s (%s)\n",
		summary.PeriodStart.Format(time.RFC3339), summary.PeriodEnd.Format(time.RFC3339),
		time.Duration(summary.DurationSeconds)*time.Second)
	if summary.LastGateway != "" {
		fmt.Fprintf(w, "last gateway: %s via %s\n", summary.LastGateway, summary.LastInterface)
	}
	fmt.Fprintln(w, "gateways seen:")
	for _, gw := range summary.Gateways {
		fmt.Fprintf(w, "  %s  periods=%d  active=%s\n", gw.Gateway, gw.Periods,
			time.Duration(gw.ActiveSeconds)*time.Second)
	}
	if summary.SkippedLines > 0 {
		fmt.Fprintf(w, "skipped lines: %d\n", summary.SkippedLines)
	}
}

// reportJSON prints the same summary as report, as one indented JSON
// object, for scripts and tickets. An empty log still yields a valid
// summary with zero counts and an empty gateways list.
func reportJSON(w io.Writer, events []Event, skipped int) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(summarize(events, skipped))
}

// reportQuiet prints the report as one key=value line, for scripts and
// a quick glance in a ticket.
func reportQuiet(w io.Writer, events []Event, skipped int) {
	summary := summarize(events, skipped)
	line := fmt.Sprintf("events=%d changes=%d alerts=%d errors=%d skipped=%d",
		summary.Events, summary.Changes, summary.Alerts, summary.Errors,
		summary.SkippedLines)
	if summary.LastGateway != "" {
		line += fmt.Sprintf(" last_gateway=%s interface=%s",
			summary.LastGateway, summary.LastInterface)
	}
	fmt.Fprintln(w, line)
}
