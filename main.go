// gwflip watches the default gateway and logs every change.
//
// Usage:
//
//	gwflip [once] [--format text|json]
//	gwflip watch [--interval 5s] [--duration 10m] [--log gwflip.jsonl]
//	             [--format text|jsonl] [--flip-count 3] [--flip-window 5m]
//	gwflip report --log gwflip.jsonl [--format text|json]
//	gwflip --report gwflip.jsonl [--json]
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"
)

const version = "0.4.0"

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "gwflip:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return runOnce(nil, stdout)
	}
	switch args[0] {
	case "once":
		return runOnce(args[1:], stdout)
	case "watch":
		return runWatchCmd(args[1:], stdout)
	case "report":
		return runReportCmd(args[1:], stdout)
	case "--report":
		if len(args) < 2 {
			return fmt.Errorf("--report needs a log file path")
		}
		return runReportCmd(append([]string{"--log", args[1]}, args[2:]...), stdout)
	case "--version", "-version", "version":
		fmt.Fprintf(stdout, "gwflip %s\n", version)
		return nil
	case "-h", "--help", "help":
		usage(stdout)
		return nil
	default:
		// Allow `gwflip --format json` as shorthand for once.
		if len(args[0]) > 0 && args[0][0] == '-' {
			return runOnce(args, stdout)
		}
		usage(stderr)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `gwflip - watch the default gateway, log every flip

Usage:
  gwflip [once] [--format text|json]
      Print the current default gateway and interface, then exit.

  gwflip watch [--interval 5s] [--duration 0] [--log FILE]
               [--format text|jsonl] [--flip-count 3] [--flip-window 5m]
      Poll the default route. Log the initial route and every change
      with a timestamp. Alert when the gateway changes flip-count times
      inside flip-window. Duration 0 runs until Ctrl+C.
      Events go to stdout and, with --log, are appended to FILE too.

  gwflip report --log FILE [--format text|json] [--json] [--quiet]
  gwflip --report FILE [--format text|json] [--json] [--quiet]
      Summarise a log written by watch (JSONL or text).
      --format json (or --json) prints a structured summary for scripts
      and tickets instead of the text report. --quiet prints one
      key=value summary line.

  gwflip --version
`)
}

func runOnce(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("once", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	format := fs.String("format", "text", "output format: text or json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	r, err := currentRoute()
	if err != nil {
		return err
	}
	if *format == "json" {
		data, err := json.Marshal(r)
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, string(data))
		return nil
	}
	if *format != "text" {
		return fmt.Errorf("unknown format %q (text or json)", *format)
	}
	split := ""
	if r.SplitDefault {
		split = " split_default=true"
	}
	fmt.Fprintf(stdout, "gateway=%s interface=%s metric=%d%s\n", r.Gateway, r.Interface, r.Metric, split)
	return nil
}

func runWatchCmd(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	interval := fs.Duration("interval", 5*time.Second, "poll interval")
	duration := fs.Duration("duration", 0, "how long to watch (0 = until Ctrl+C)")
	logPath := fs.String("log", "", "append events to this file as well as stdout")
	format := fs.String("format", "text", "event format: text or jsonl")
	flipCount := fs.Int("flip-count", 3, "changes inside flip-window that raise an alert (0 disables)")
	flipWindow := fs.Duration("flip-window", 5*time.Minute, "window for flip detection")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *format != "text" && *format != "jsonl" {
		return fmt.Errorf("unknown format %q (text or jsonl)", *format)
	}
	if *flipCount < 0 {
		return fmt.Errorf("flip-count must be >= 0")
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *duration < 0 {
		return fmt.Errorf("duration must be >= 0 (0 = until Ctrl+C), got %s", *duration)
	}
	if *interval <= 0 {
		return fmt.Errorf("interval must be positive, got %s", *interval)
	}
	if *flipCount > 0 && *flipWindow <= 0 {
		return fmt.Errorf("flip-window must be positive when flip-count > 0, got %s", *flipWindow)
	}

	writers := []io.Writer{stdout}
	if *logPath != "" {
		f, err := os.OpenFile(*logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		writers = append(writers, f)
	}
	out := io.MultiWriter(writers...)
	sink := func(ev Event) error { return writeEvent(out, ev, *format) }

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return runWatch(ctx, currentRoute, *interval, *duration, newDetector(*flipCount, *flipWindow), sink)
}

func runReportCmd(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	logPath := fs.String("log", "", "log file to summarise")
	format := fs.String("format", "text", "output format: text or json")
	asJSON := fs.Bool("json", false, "shorthand for --format json")
	quiet := fs.Bool("quiet", false, "one key=value summary line")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path := *logPath
	if path == "" && fs.NArg() > 0 {
		path = fs.Arg(0)
	}
	if fs.NArg() > 1 || (*logPath != "" && fs.NArg() > 0) {
		return fmt.Errorf("unexpected argument %q", fs.Arg(fs.NArg()-1))
	}
	if path == "" {
		return fmt.Errorf("report needs --log FILE")
	}
	if *asJSON {
		*format = "json"
	}
	if *quiet && *format == "json" {
		return fmt.Errorf("--quiet cannot be combined with --format json")
	}
	return runReport(path, *format, *quiet, stdout)
}

func runReport(path, format string, quiet bool, stdout io.Writer) error {
	if format != "text" && format != "json" {
		return fmt.Errorf("unknown format %q (text or json)", format)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	events, skipped, err := parseLog(f)
	if err != nil {
		return err
	}
	if format == "json" {
		return reportJSON(stdout, events, skipped)
	}
	if quiet {
		reportQuiet(stdout, events, skipped)
		return nil
	}
	report(stdout, events, skipped)
	return nil
}
