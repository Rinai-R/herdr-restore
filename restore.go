package main

// When herdr-core loses its programs (its holder process ends: `hc server stop`, a crash, a reboot),
// kept terminals come back running a fresh shell where omp ran. herdr-restore notes which omp session
// each terminal runs and under which holder; when that holder is gone and the terminal sits at a bare
// shell, it starts omp on the same session again with --restore, which also goes on with the turn
// and subagents that were cut off. An omp that ended while its holder lived (someone quit it) is
// forgotten, never restarted.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Shells herdr's keep puts back in a terminal whose program was lost.
// (nu is left out: the restore command is POSIX shell, `cd … && env …`.)
var shells = []string{"zsh", "bash", "sh", "fish", "dash"}

// A main session file: sessions/<project>/<time>_<id>.jsonl. Subagent sessions
// (<session>/<Name>.jsonl) and other files under a session directory do not match.
var mainSession = regexp.MustCompile(`/sessions/[^/]+/\d{4}-\d\d-\d\dT[0-9-]+Z_[0-9a-f-]+\.jsonl$`)

// Flags that shape how omp runs rather than what it works on, carried over to the restored run.
// Everything else is dropped: the task prompt and session picks (--resume, --fork), and settings
// the session file itself keeps (--model, --thinking).
var (
	keptBoolFlags  = []string{"--auto-approve", "--allow-home"}
	keptValueFlags = []string{"--approval-mode", "--profile"}
)

// record is what a terminal last ran: enough to start it again.
type record struct {
	SessionFile string            `json:"session_file"`
	Argv        []string          `json:"argv"`
	Cwd         string            `json:"cwd"`
	Env         map[string]string `json:"env,omitempty"`
	Holder      string            `json:"holder"`
	SeenAt      time.Time         `json:"seen_at"`
}

type restorer struct {
	hc       herdr
	state    string   // state file
	keepEnv  []string // variable names to carry over; "PREFIX*" matches a prefix
	notify   func(string)
	home     string
	records  map[string]record
	loaded   bool
	restored []string // what the last check restored, "address: session"
}

func (r *restorer) load() error {
	if r.loaded {
		return nil
	}
	r.records = map[string]record{}
	raw, err := os.ReadFile(r.state)
	if errors.Is(err, fs.ErrNotExist) {
		r.loaded = true
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &r.records); err != nil {
		return fmt.Errorf("%s: %w", r.state, err)
	}
	r.loaded = true
	return nil
}

func (r *restorer) save() error {
	raw, err := json.MarshalIndent(r.records, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(r.state), 0o700); err != nil {
		return err
	}
	tmp := r.state + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, r.state)
}

// check notes the session of every omp terminal and restarts the ones herdr-core lost. herdr being
// unreachable only skips this check.
func (r *restorer) check() error {
	r.restored = nil
	if err := r.load(); err != nil {
		return err
	}
	holder, holders, err := r.hc.holders()
	if err != nil {
		slog.Warn("herdr status unavailable", "err", err)
		return nil
	}
	terms, err := r.hc.list()
	if err != nil {
		slog.Warn("herdr list unavailable", "err", err)
		return nil
	}
	live := map[string]bool{}
	held := map[string]string{} // what each live omp terminal runs (session file or owner-lock:<id>) → address
	var bare []terminal
	for _, t := range terms {
		if t.State != "live" {
			continue
		}
		live[t.Address] = true
		switch {
		case t.Agent == "omp":
			fg, err := r.hc.foreground(t.Address)
			if err != nil || fg == nil {
				continue
			}
			file := r.sessionOf(fg)
			if file == "" {
				continue // not known yet: keep what was last seen there
			}
			held[file] = t.Address
			if strings.HasPrefix(file, "owner-lock:") {
				continue
			}
			cwd := fg.Cwd
			if cwd == "" {
				cwd = t.Cwd
			}
			r.records[t.Address] = record{SessionFile: file, Argv: fg.Argv, Cwd: cwd, Env: r.envOf(fg.Pid), Holder: holder, SeenAt: time.Now()}
		case slices.Contains(shells, t.Agent):
			bare = append(bare, t)
		default:
			// Another program runs there now: the terminal was put to other use.
			if rec, ok := r.records[t.Address]; ok && slices.Contains(holders, rec.Holder) {
				delete(r.records, t.Address)
			}
		}
	}
	for address := range r.records {
		if !live[address] {
			delete(r.records, address)
		}
	}
	for _, t := range bare {
		rec, ok := r.records[t.Address]
		if !ok {
			continue
		}
		if slices.Contains(holders, rec.Holder) {
			delete(r.records, t.Address) // omp ended while its holder lived: someone quit it
			continue
		}
		if r.restore(t, rec, held) {
			r.restored = append(r.restored, t.Address+": "+filepath.Base(rec.SessionFile))
		}
	}
	if err := r.save(); err != nil {
		return err
	}
	if len(r.restored) > 0 && r.notify != nil {
		r.notify("herdr-core lost its programs; omp was started again in the same terminals, on the same sessions:\n- " + strings.Join(r.restored, "\n- "))
	}
	return nil
}

// restore starts omp on rec's session in terminal t, a shell left where herdr-core lost it. The record
// is dropped once settled either way; it stays only when sending failed, to try again.
func (r *restorer) restore(t terminal, rec record, held map[string]string) bool {
	skip := func(why string) bool {
		slog.Info("not restoring", "terminal", t.Address, "session", rec.SessionFile, "why", why)
		delete(r.records, t.Address)
		return false
	}
	fg, err := r.hc.foreground(t.Address)
	if err != nil {
		slog.Warn("terminal unreadable", "terminal", t.Address, "err", err)
		return false
	}
	if fg == nil || fg.Pid != fg.RootPid {
		return skip("something runs in the shell")
	}
	if _, err := os.Stat(rec.SessionFile); err != nil {
		return skip("session file missing")
	}
	for found, address := range held {
		if sameSession(found, rec.SessionFile) {
			return skip("session runs in " + address)
		}
	}
	if r.openElsewhere(rec.SessionFile) {
		return skip("session open in another process")
	}
	if err := r.hc.send(t.Address, command(rec)); err != nil {
		slog.Warn("send failed", "terminal", t.Address, "err", err)
		return false
	}
	slog.Info("restored", "terminal", t.Address, "session", rec.SessionFile)
	delete(r.records, t.Address)
	return true
}

// sessionOf is the omp session fg runs: the main session file it holds open (the one of its owner
// lock when it holds several); else "owner-lock:<id>" when it holds only omp's
// session-owners/<id>.lock (a fork that has not written yet); else the file its command line resumes
// (`--resume`/`--restore <file>`: not held open until it writes). "" if none.
func (r *restorer) sessionOf(fg *foreground) string {
	if out, err := run(30*time.Second, "lsof", "-p", fmt.Sprint(fg.Pid), "-Fn"); err == nil {
		lock := ""
		var files []string
		for _, l := range strings.Split(out, "\n") {
			name, ok := strings.CutPrefix(l, "n")
			if !ok {
				continue
			}
			if strings.Contains(name, "/.omp/") && mainSession.MatchString(name) {
				files = append(files, name)
			}
			if dir, file := filepath.Split(name); strings.HasSuffix(dir, "/session-owners/") && strings.HasSuffix(file, ".lock") {
				lock = strings.TrimSuffix(file, ".lock")
			}
		}
		for _, f := range files {
			if lock != "" && strings.HasSuffix(f, "_"+lock+".jsonl") {
				return f
			}
		}
		if len(files) > 0 {
			return files[0]
		}
		if lock != "" {
			return "owner-lock:" + lock
		}
	}
	argv := fg.Argv
	for i, a := range argv {
		file := ""
		if (a == "--resume" || a == "-r" || a == "--restore") && i+1 < len(argv) {
			file = argv[i+1]
		} else if v, ok := strings.CutPrefix(a, "--resume="); ok {
			file = v
		} else if v, ok := strings.CutPrefix(a, "--restore="); ok {
			file = v
		}
		if file == "" || !strings.HasSuffix(file, ".jsonl") {
			continue
		}
		if !filepath.IsAbs(file) {
			file = filepath.Join(fg.Cwd, file)
		}
		return file
	}
	return ""
}

// sameSession: what sessionOf found is session file file (omp names a session file <time>_<id>.jsonl,
// the id of its owner lock).
func sameSession(found, file string) bool {
	if id, ok := strings.CutPrefix(found, "owner-lock:"); ok {
		return id != "" && strings.HasSuffix(filepath.Base(file), "_"+id+".jsonl")
	}
	return found != "" && canonical(found) == canonical(file)
}

func canonical(p string) string {
	if c, err := filepath.EvalSymlinks(p); err == nil {
		return c
	}
	return filepath.Clean(p)
}

// openElsewhere: some process (omp outside herdr, omp-mobile) has the session file or its owner lock
// open.
func (r *restorer) openElsewhere(file string) bool {
	paths := []string{file}
	if _, id, ok := strings.Cut(strings.TrimSuffix(filepath.Base(file), ".jsonl"), "_"); ok && id != "" {
		lock := filepath.Join(r.home, ".omp", "run", "session-owners", id+".lock")
		if _, err := os.Stat(lock); err == nil {
			paths = append(paths, lock)
		}
	}
	out, err := run(30*time.Second, "lsof", append([]string{"-t", "--"}, paths...)...)
	// lsof exits 1 when nothing has the paths open.
	return strings.TrimSpace(out) != "" && (err == nil || strings.Contains(err.Error(), "exit status 1"))
}

var envStart = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// envOf is the variables of r.keepEnv in process pid's environment, read from `ps -E`, which prints
// the command line followed by the environment, space separated. A value runs to the next NAME=
// token; the last occurrence of a name wins, since the environment comes after the arguments.
func (r *restorer) envOf(pid int) map[string]string {
	if len(r.keepEnv) == 0 {
		return nil
	}
	out, err := run(30*time.Second, "ps", "-E", "-ww", "-o", "command=", "-p", fmt.Sprint(pid))
	if err != nil {
		return nil
	}
	tokens := strings.Split(strings.TrimRight(out, "\n"), " ")
	env := map[string]string{}
	for i := 0; i < len(tokens); i++ {
		if !envStart.MatchString(tokens[i]) {
			continue
		}
		name, value, _ := strings.Cut(tokens[i], "=")
		j := i + 1
		for ; j < len(tokens) && !envStart.MatchString(tokens[j]); j++ {
			value += " " + tokens[j]
		}
		if r.keeps(name) {
			env[name] = value
		}
		i = j - 1
	}
	if len(env) == 0 {
		return nil
	}
	return env
}

func (r *restorer) keeps(name string) bool {
	for _, k := range r.keepEnv {
		if p, ok := strings.CutSuffix(k, "*"); ok && strings.HasPrefix(name, p) || name == k {
			return true
		}
	}
	return false
}

// restoreArgs is argv with only the kept flags, resuming file with --restore.
func restoreArgs(argv []string, file string) []string {
	out := []string{argv[0]}
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if slices.Contains(keptBoolFlags, a) {
			out = append(out, a)
			continue
		}
		name, _, inline := strings.Cut(a, "=")
		if !slices.Contains(keptValueFlags, name) {
			continue
		}
		if inline {
			out = append(out, a)
		} else if i+1 < len(argv) {
			out = append(out, a, argv[i+1])
			i++
		}
	}
	return append(out, "--restore", file)
}

// command is the shell line that starts rec's omp again in its directory, with its kept environment.
func command(rec record) string {
	argv := rec.Argv
	if len(argv) == 0 {
		argv = []string{"omp"}
	}
	parts := []string{"cd", shellQuote(rec.Cwd), "&&"}
	if len(rec.Env) > 0 {
		parts = append(parts, "env")
		names := make([]string, 0, len(rec.Env))
		for k := range rec.Env {
			names = append(names, k)
		}
		slices.Sort(names)
		for _, k := range names {
			parts = append(parts, shellQuote(k+"="+rec.Env[k]))
		}
	}
	for _, a := range restoreArgs(argv, rec.SessionFile) {
		parts = append(parts, shellQuote(a))
	}
	return strings.Join(parts, " ")
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
