package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// reportFixtureEvents mirrors the README example: two gateways flipping,
// ending on 198.51.100.1, with one alert.
func reportFixtureEvents() []Event {
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	return []Event{
		{Timestamp: t0, Type: "initial", Gateway: "192.0.2.1", Interface: "eth0", Metric: 100},
		{Timestamp: t0.Add(4*time.Minute + 31*time.Second), Type: "change", Gateway: "198.51.100.1", Interface: "wlan0",
			PreviousGateway: "192.0.2.1", PreviousInterface: "eth0", Metric: 600},
		{Timestamp: t0.Add(5*time.Minute + 2*time.Second), Type: "change", Gateway: "192.0.2.1", Interface: "eth0",
			PreviousGateway: "198.51.100.1", PreviousInterface: "wlan0", Metric: 100},
		{Timestamp: t0.Add(5*time.Minute + 40*time.Second), Type: "change", Gateway: "198.51.100.1", Interface: "wlan0",
			PreviousGateway: "192.0.2.1", PreviousInterface: "eth0", Metric: 600},
		{Timestamp: t0.Add(5*time.Minute + 40*time.Second), Type: "alert", Gateway: "198.51.100.1", Interface: "wlan0",
			ChangesInWindow: 3, Window: "5m0s", Message: "gateway flipped 3 times in 5m0s"},
	}
}

func TestSummarizeCountsAndGateways(t *testing.T) {
	summary := summarize(reportFixtureEvents(), 2)
	if summary.Events != 5 || summary.Changes != 3 || summary.Alerts != 1 || summary.Errors != 0 {
		t.Fatalf("counts: %+v, want 5 events / 3 changes / 1 alert / 0 errors", summary)
	}
	if summary.SkippedLines != 2 {
		t.Fatalf("skipped = %d, want 2", summary.SkippedLines)
	}
	if summary.DurationSeconds != 340 {
		t.Fatalf("duration = %ds, want 340s", summary.DurationSeconds)
	}
	if summary.LastGateway != "198.51.100.1" || summary.LastInterface != "wlan0" {
		t.Fatalf("last = %s via %s, want 198.51.100.1 via wlan0", summary.LastGateway, summary.LastInterface)
	}
	want := []gatewaySummary{
		{Gateway: "192.0.2.1", Periods: 2, ActiveSeconds: 309},
		{Gateway: "198.51.100.1", Periods: 2, ActiveSeconds: 31},
	}
	if len(summary.Gateways) != len(want) {
		t.Fatalf("gateways: %+v, want %+v", summary.Gateways, want)
	}
	for i := range want {
		if summary.Gateways[i] != want[i] {
			t.Fatalf("gateway %d: %+v, want %+v", i, summary.Gateways[i], want[i])
		}
	}
}

func TestReportJSONIsStructured(t *testing.T) {
	var buf bytes.Buffer
	if err := reportJSON(&buf, reportFixtureEvents(), 0); err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("report --format json did not emit valid JSON: %v\n%s", err, buf.String())
	}
	if decoded["events"] != float64(5) || decoded["last_gateway"] != "198.51.100.1" {
		t.Fatalf("decoded summary: %v", decoded)
	}
	if decoded["period_start"] != "2026-12-22T12:00:00Z" || decoded["period_end"] != "2026-12-22T12:05:40Z" {
		t.Fatalf("period: %v -> %v", decoded["period_start"], decoded["period_end"])
	}
	gateways, ok := decoded["gateways"].([]any)
	if !ok || len(gateways) != 2 {
		t.Fatalf("gateways: %v", decoded["gateways"])
	}
	first, ok := gateways[0].(map[string]any)
	if !ok || first["gateway"] != "192.0.2.1" || first["active_seconds"] != float64(309) {
		t.Fatalf("first gateway: %v", gateways[0])
	}
}

func TestReportJSONEmptyLog(t *testing.T) {
	var buf bytes.Buffer
	if err := reportJSON(&buf, nil, 1); err != nil {
		t.Fatal(err)
	}
	var summary reportSummary
	if err := json.Unmarshal(buf.Bytes(), &summary); err != nil {
		t.Fatalf("empty-log JSON invalid: %v\n%s", err, buf.String())
	}
	if summary.Events != 0 || summary.SkippedLines != 1 || summary.Gateways == nil || len(summary.Gateways) != 0 {
		t.Fatalf("empty summary: %+v", summary)
	}
	if strings.Contains(buf.String(), "period_start") {
		t.Fatalf("empty summary should omit period:\n%s", buf.String())
	}
}

func TestReportCmdJSONFlags(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "gwflip.jsonl")
	var logBuf bytes.Buffer
	for _, ev := range reportFixtureEvents() {
		if err := writeEvent(&logBuf, ev, "jsonl"); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(logPath, logBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{
		{"report", "--log", logPath, "--format", "json"},
		{"report", "--log", logPath, "--json"},
		{"--report", logPath, "--json"},
	} {
		var out, errOut bytes.Buffer
		if err := run(args, &out, &errOut); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		var summary reportSummary
		if err := json.Unmarshal(out.Bytes(), &summary); err != nil {
			t.Fatalf("%v: invalid JSON %v\n%s", args, err, out.String())
		}
		if summary.Events != 5 || summary.LastGateway != "198.51.100.1" {
			t.Fatalf("%v: summary %+v", args, summary)
		}
	}

	// Text stays the default, and a bad format is an error, not a fallback.
	var out, errOut bytes.Buffer
	if err := run([]string{"report", "--log", logPath}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "events: 5 (changes: 3, alerts: 1, errors: 0)") {
		t.Fatalf("default report should stay text:\n%s", out.String())
	}
	if err := run([]string{"report", "--log", logPath, "--format", "yaml"}, &out, &errOut); err == nil {
		t.Fatal("unknown report format should error")
	}
}

func TestReportQuietOneLine(t *testing.T) {
	var out bytes.Buffer
	reportQuiet(&out, reportFixtureEvents(), 2)
	got := strings.TrimSpace(out.String())
	want := "events=5 changes=3 alerts=1 errors=0 skipped=2 last_gateway=198.51.100.1 interface=wlan0"
	if got != want {
		t.Fatalf("quiet report %q, want %q", got, want)
	}
	out.Reset()
	reportQuiet(&out, nil, 0)
	if got := strings.TrimSpace(out.String()); got != "events=0 changes=0 alerts=0 errors=0 skipped=0" {
		t.Fatalf("quiet empty report %q", got)
	}
}

func TestReportQuietRejectsJSON(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "gwflip.jsonl")
	if err := os.WriteFile(logPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if err := run([]string{"report", "--log", logPath, "--quiet", "--json"}, &out, &errOut); err == nil {
		t.Fatal("--quiet with --json should error")
	}
}
