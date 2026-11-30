package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const usage = `herdr-restore: start omp again in herdr terminals after herdr-core loses its programs.

Usage:
  herdr-restore [flags]          check every --interval until stopped (run it under launchd)
  herdr-restore --once [flags]   check once
  herdr-restore status [flags]   print the session recorded for each terminal

Flags:
`

func main() {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	args := os.Args[1:]
	status := len(args) > 0 && args[0] == "status"
	if status {
		args = args[1:]
	}
	fl := flag.NewFlagSet("herdr-restore", flag.ExitOnError)
	fl.Usage = func() { fmt.Fprint(os.Stderr, usage); fl.PrintDefaults() }
	hcBin := fl.String("hc", defaultHC(home), "herdr-core client")
	state := fl.String("state", filepath.Join(home, ".local", "state", "herdr-restore", "sessions.json"), "where the recorded sessions are kept")
	interval := fl.Duration("interval", 30*time.Second, "time between checks")
	keepEnv := fl.String("keep-env", "PATH", "comma-separated variables of omp's environment to start it with again; NAME* matches a prefix")
	notify := fl.String("notify", "", "shell command run with what was restored on stdin, e.g. a chat notifier")
	once := fl.Bool("once", false, "check once and exit")
	fl.Parse(args)

	r := &restorer{hc: herdr{bin: *hcBin}, state: *state, home: home}
	for _, k := range strings.Split(*keepEnv, ",") {
		if k = strings.TrimSpace(k); k != "" {
			r.keepEnv = append(r.keepEnv, k)
		}
	}
	if *notify != "" {
		r.notify = func(text string) {
			cmd := exec.Command("/bin/sh", "-c", *notify)
			cmd.Stdin = strings.NewReader(text)
			if out, err := cmd.CombinedOutput(); err != nil {
				slog.Warn("notify failed", "err", err, "output", strings.TrimSpace(string(out)))
			}
		}
	}
	if status {
		if err := r.load(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		out, _ := json.MarshalIndent(r.records, "", "  ")
		fmt.Println(string(out))
		return
	}
	for {
		if err := r.check(); err != nil {
			slog.Error("check failed", "err", err)
			if *once {
				os.Exit(1)
			}
		}
		if *once {
			return
		}
		time.Sleep(*interval)
	}
}

// defaultHC is ~/.local/bin/hc when it exists (launchd's PATH does not have it), else hc on PATH.
func defaultHC(home string) string {
	p := filepath.Join(home, ".local", "bin", "hc")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return "hc"
}
