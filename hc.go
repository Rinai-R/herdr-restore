package main

// Thin client of herdr-core's `hc` and the few process facts herdr-restore needs.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

type terminal struct {
	Address string `json:"address"`
	Agent   string `json:"agent"`
	State   string `json:"state"`
	Cwd     string `json:"cwd"`
}

// foreground is a terminal's foreground program; RootPid is the terminal's own program (the same
// process when nothing runs inside it).
type foreground struct {
	Pid     int
	RootPid int
	Name    string
	Argv    []string
	Cwd     string
}

type herdr struct {
	bin string
}

// run executes a command and returns its stdout; a non-zero exit is an error carrying stderr.
func run(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = hcFreeEnv()
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return out.String(), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args[:min(len(args), 1)], " "), err, msg)
	}
	return out.String(), nil
}

// hcFreeEnv is this process's environment without the variables hc uses to attribute calls to a
// terminal (when started from inside one, hc would otherwise treat what we start as its children).
func hcFreeEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "HC_TERMINAL_ID=") || strings.HasPrefix(kv, "HC_SCOPE=") || strings.HasPrefix(kv, "HC_TERMINAL_SOCKET=") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

// holders is the holder new terminals go to now and every live holder (`hc server status`).
func (h herdr) holders() (string, []string, error) {
	out, err := run(30*time.Second, h.bin, "server", "status", "--json")
	if err != nil {
		return "", nil, err
	}
	var st struct {
		Holder *struct {
			Instance string `json:"instance"`
		} `json:"holder"`
		Holders []struct {
			Instance string `json:"instance"`
		} `json:"holders"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		return "", nil, fmt.Errorf("hc server status: %w", err)
	}
	if st.Holder == nil || st.Holder.Instance == "" {
		return "", nil, errors.New("hc server status: no current holder")
	}
	var all []string
	for _, x := range st.Holders {
		all = append(all, x.Instance)
	}
	return st.Holder.Instance, all, nil
}

func (h herdr) list() ([]terminal, error) {
	out, err := run(90*time.Second, h.bin, "ls", "--json")
	if err != nil {
		return nil, err
	}
	var ls struct {
		Terminals []terminal `json:"terminals"`
	}
	if err := json.Unmarshal([]byte(out), &ls); err != nil {
		return nil, fmt.Errorf("hc ls: %w", err)
	}
	return ls.Terminals, nil
}

// foreground is nil when hc reports none.
func (h herdr) foreground(address string) (*foreground, error) {
	out, err := run(90*time.Second, h.bin, "get", address, "--json")
	if err != nil {
		return nil, err
	}
	var t struct {
		Pid        *int `json:"pid"`
		Foreground *struct {
			Pid  *int     `json:"pid"`
			Name string   `json:"name"`
			Argv []string `json:"argv"`
			Cwd  string   `json:"cwd"`
		} `json:"foreground"`
	}
	if err := json.Unmarshal([]byte(out), &t); err != nil {
		return nil, fmt.Errorf("hc get %s: %w", address, err)
	}
	if t.Foreground == nil || t.Foreground.Pid == nil || t.Pid == nil {
		return nil, nil
	}
	return &foreground{Pid: *t.Foreground.Pid, RootPid: *t.Pid, Name: t.Foreground.Name, Argv: t.Foreground.Argv, Cwd: t.Foreground.Cwd}, nil
}

// send pastes text and presses Enter; hc waits for a person's unfinished draft.
func (h herdr) send(address, text string) error {
	_, err := run(120*time.Second, h.bin, "send", address, text, "--json")
	return err
}
