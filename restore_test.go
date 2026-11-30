package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// fakeHC answers from files in its directory: ls.json, server.json, term-<t>.json; send is logged to
// calls.log (or fails while send-fails exists).
const fakeHC = `#!/bin/sh
d=$(dirname "$0")
cmd=$1; shift
case "$cmd" in
  ls) cat "$d/ls.json" ;;
  server) cat "$d/server.json" ;;
  get) if [ -f "$d/term-$1.json" ]; then cat "$d/term-$1.json"; else echo "terminal not found: $1" >&2; exit 1; fi ;;
  send) if [ -f "$d/send-fails" ]; then echo "send timed out" >&2; exit 1; fi
        printf '%s\t%s\n' "$1" "$2" >>"$d/calls.log" ;;
  *) echo "unknown $cmd" >&2; exit 2 ;;
esac
`

// fakeLsof: `-p <pid>` prints lsof-<pid>.out; `-t` prints lsof-t.out.
const fakeLsof = `#!/bin/sh
d=$(dirname "$0")
if [ "$1" = -t ]; then cat "$d/lsof-t.out" 2>/dev/null; exit 0; fi
cat "$d/lsof-$2.out" 2>/dev/null
`

// fakePs prints ps-<pid>.out for ` + "`ps -E -ww -o command= -p <pid>`" + `.
const fakePs = `#!/bin/sh
for a; do pid=$a; done
cat "$(dirname "$0")/ps-$pid.out" 2>/dev/null
`

type env struct {
	t    *testing.T
	dir  string
	r    *restorer
	file string
}

func newEnv(t *testing.T) *env {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	must(t, os.MkdirAll(bin, 0o755))
	for name, body := range map[string]string{"hc": fakeHC, "lsof": fakeLsof, "ps": fakePs} {
		must(t, os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755))
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	sessions := filepath.Join(dir, ".omp", "agent", "sessions", "-w")
	must(t, os.MkdirAll(sessions, 0o755))
	file := filepath.Join(sessions, "2026-11-30T01-00-00-000Z_abc.jsonl")
	must(t, os.WriteFile(file, []byte(`{"type":"session"}`+"\n"), 0o644))
	e := &env{t: t, dir: dir, file: file}
	e.r = &restorer{hc: herdr{bin: filepath.Join(bin, "hc")}, state: filepath.Join(dir, "state", "sessions.json"), home: dir}
	e.pool()
	return e
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (e *env) write(name, body string) {
	e.t.Helper()
	must(e.t, os.WriteFile(filepath.Join(e.dir, "bin", name), []byte(body), 0o644))
}

func (e *env) json(name string, v any) {
	e.t.Helper()
	raw, err := json.Marshal(v)
	must(e.t, err)
	e.write(name, string(raw))
}

func (e *env) holder(instance string) {
	e.json("server.json", map[string]any{"holder": map[string]any{"instance": instance}, "holders": []any{map[string]any{"instance": instance}}})
}

func (e *env) pool(rows ...map[string]any) {
	if rows == nil {
		rows = []map[string]any{}
	}
	e.json("ls.json", map[string]any{"terminals": rows})
}

// omp: terminal addr runs omp (pid) with argv in "/w x", holding file open.
func (e *env) omp(addr string, pid int, file string, argv ...string) map[string]any {
	e.json("term-"+addr+".json", map[string]any{"pid": 100 + pid, "foreground": map[string]any{"pid": pid, "name": "omp", "argv": argv, "cwd": "/w x"}})
	e.write("lsof-"+strconv.Itoa(pid)+".out", "p"+strconv.Itoa(pid)+"\nn"+file+"\n")
	return map[string]any{"address": addr, "agent": "omp", "state": "live", "cwd": "/w x"}
}

// shell: terminal addr is back at a bare zsh (busy: something runs inside it).
func (e *env) shell(addr string, busy bool) map[string]any {
	fg := 900
	if busy {
		fg = 901
	}
	e.json("term-"+addr+".json", map[string]any{"pid": 900, "foreground": map[string]any{"pid": fg, "name": "zsh", "argv": []string{"/bin/zsh", "-l"}, "cwd": "/w x"}})
	return map[string]any{"address": addr, "agent": "zsh", "state": "live", "cwd": "/w x"}
}

func (e *env) check() {
	e.t.Helper()
	must(e.t, e.r.check())
}

func (e *env) sends() []string {
	raw, _ := os.ReadFile(filepath.Join(e.dir, "bin", "calls.log"))
	return strings.FieldsFunc(string(raw), func(r rune) bool { return r == '\n' })
}

// recorded reads the state file, as a restarted herdr-restore would.
func (e *env) recorded(addr string) (record, bool) {
	e.t.Helper()
	fresh := &restorer{state: e.r.state}
	must(e.t, fresh.load())
	rec, ok := fresh.records[addr]
	return rec, ok
}

// lostAfterSeen: t3 ran omp on e.file under holder h1; then herdr-core lost it (holder h2) and t3 is
// a shell.
func (e *env) lostAfterSeen(argv ...string) {
	e.t.Helper()
	e.holder("h1")
	e.pool(e.omp("t3", 4242, e.file, argv...))
	e.check()
	if _, ok := e.recorded("t3"); !ok {
		e.t.Fatal("omp terminal t3 not recorded")
	}
	e.holder("h2")
	e.pool(e.shell("t3", false))
}

func TestStartsLostOmpOnItsSession(t *testing.T) {
	e := newEnv(t)
	var notes []string
	e.r.notify = func(s string) { notes = append(notes, s) }
	e.lostAfterSeen("omp", "--auto-approve", "--model", "opus", "[task] old prompt")
	e.check()
	want := "t3\tcd '/w x' && 'omp' '--auto-approve' '--restore' '" + e.file + "'"
	if got := e.sends(); !slices.Equal(got, []string{want}) {
		t.Fatalf("sends = %q, want %q", got, want)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "t3: "+filepath.Base(e.file)) {
		t.Fatalf("notes = %q", notes)
	}
	// Restored once: a shell still there on the next check is not sent omp again.
	e.check()
	if got := e.sends(); len(got) != 1 {
		t.Fatalf("restored twice: %q", got)
	}
}

// The record survives a restart of herdr-restore itself (launchd starting it after a reboot).
func TestRestoresFromStateOfAnEarlierRun(t *testing.T) {
	e := newEnv(t)
	e.lostAfterSeen("omp")
	e.r = &restorer{hc: e.r.hc, state: e.r.state, home: e.dir}
	e.check()
	if got := e.sends(); len(got) != 1 {
		t.Fatalf("sends = %q, want one restore", got)
	}
}

func TestLeavesOmpSomeoneQuit(t *testing.T) {
	e := newEnv(t)
	e.holder("h1")
	e.pool(e.omp("t3", 4242, e.file, "omp"))
	e.check()
	// omp exits while holder h1 lives on: someone quit it.
	e.pool(e.shell("t3", false))
	e.check()
	// A later herdr-core restart does not bring it back either.
	e.holder("h2")
	e.check()
	if got := e.sends(); len(got) != 0 {
		t.Fatalf("restarted an omp that was quit: %q", got)
	}
}

func TestSkips(t *testing.T) {
	cases := []struct {
		name  string
		setup func(e *env)
	}{
		{"session already runs in another terminal", func(e *env) {
			e.pool(e.shell("t3", false), e.omp("t5", 5555, e.file, "omp"))
		}},
		{"session open in a process outside herdr", func(e *env) {
			e.write("lsof-t.out", "7777\n")
		}},
		{"owner lock held outside herdr", func(e *env) {
			lock := filepath.Join(e.dir, ".omp", "run", "session-owners", "abc.lock")
			must(e.t, os.MkdirAll(filepath.Dir(lock), 0o755))
			must(e.t, os.WriteFile(lock, nil, 0o644))
			lsof := "#!/bin/sh\nfor a; do [ \"$a\" = '" + lock + "' ] && echo 7777; done; exit 0\n"
			must(e.t, os.WriteFile(filepath.Join(e.dir, "bin", "lsof"), []byte(lsof), 0o755))
		}},
		{"something runs in the shell", func(e *env) {
			e.pool(e.shell("t3", true))
		}},
		{"session file gone", func(e *env) {
			must(e.t, os.Remove(e.file))
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.lostAfterSeen("omp")
			c.setup(e)
			e.check()
			if got := e.sends(); len(got) != 0 {
				t.Fatalf("restored anyway: %q", got)
			}
			if _, ok := e.recorded("t3"); ok {
				t.Fatal("record kept: a later check could still restore it")
			}
		})
	}
}

func TestRetriesFailedSend(t *testing.T) {
	e := newEnv(t)
	e.lostAfterSeen("omp")
	e.write("send-fails", "")
	e.check()
	must(t, os.Remove(filepath.Join(e.dir, "bin", "send-fails")))
	e.check()
	if got := e.sends(); len(got) != 1 {
		t.Fatalf("sends after a failed one = %q, want one retry", got)
	}
}

func TestCarriesKeptEnvironment(t *testing.T) {
	e := newEnv(t)
	e.r.keepEnv = []string{"PATH", "MSG_ROUTER_*"}
	e.write("ps-4242.out", "omp --auto-approve [task] PATH=/fake PATH=/shim:/usr/bin HOME=/h MSG_ROUTER_ROLE=implement MSG_ROUTER_WORKER_ID=12 TITLE=a b c\n")
	e.lostAfterSeen("omp", "--auto-approve", "[task] PATH=/fake")
	e.check()
	want := "t3\tcd '/w x' && env 'MSG_ROUTER_ROLE=implement' 'MSG_ROUTER_WORKER_ID=12' 'PATH=/shim:/usr/bin' 'omp' '--auto-approve' '--restore' '" + e.file + "'"
	if got := e.sends(); !slices.Equal(got, []string{want}) {
		t.Fatalf("sends = %q, want %q", got, want)
	}
}

func TestEnvValuesWithSpaces(t *testing.T) {
	e := newEnv(t)
	e.r.keepEnv = []string{"TITLE"}
	e.write("ps-7.out", "omp PATH=/p TITLE=a b c HOME=/h\n")
	if got := e.r.envOf(7); got["TITLE"] != "a b c" || len(got) != 1 {
		t.Fatalf("envOf = %q", got)
	}
}

func TestForgetsTerminalsPutToOtherUse(t *testing.T) {
	e := newEnv(t)
	e.holder("h1")
	other := strings.TrimSuffix(e.file, ".jsonl") + "b.jsonl"
	third := strings.TrimSuffix(e.file, ".jsonl") + "c.jsonl"
	e.pool(e.omp("t3", 4242, e.file, "omp"), e.omp("t4", 4343, other, "omp"), e.omp("t6", 4444, third, "omp"))
	e.check()
	for _, a := range []string{"t3", "t4", "t6"} {
		if _, ok := e.recorded(a); !ok {
			t.Fatalf("%s not recorded", a)
		}
	}
	// t3 now runs vim (same holder); t4 has finished; t6 is gone.
	e.json("term-t3.json", map[string]any{"pid": 900, "foreground": map[string]any{"pid": 901, "name": "vim"}})
	t4 := e.omp("t4", 4343, other, "omp")
	t4["state"] = "finished"
	e.pool(map[string]any{"address": "t3", "agent": "vim", "state": "live"}, t4)
	e.check()
	for _, a := range []string{"t3", "t4", "t6"} {
		if _, ok := e.recorded(a); ok {
			t.Fatalf("record kept for %s", a)
		}
	}
}

// A fork that has not written yet holds only its owner lock: nothing to restore it from yet.
func TestDoesNotRecordOwnerLockOnly(t *testing.T) {
	e := newEnv(t)
	e.holder("h1")
	e.pool(e.omp("t3", 4242, filepath.Join(e.dir, ".omp", "run", "session-owners", "abc.lock"), "omp"))
	e.check()
	if _, ok := e.recorded("t3"); ok {
		t.Fatal("recorded a terminal that holds only an owner lock")
	}
}

// A restored omp does not hold its session open until it writes: its --restore argument names it.
func TestRecordsRestoredOmpByItsArgument(t *testing.T) {
	e := newEnv(t)
	e.holder("h1")
	e.pool(e.omp("t3", 4242, "/nothing-open", "omp", "--restore", e.file))
	e.check()
	if rec, _ := e.recorded("t3"); rec.SessionFile != e.file {
		t.Fatalf("recorded %q, want %q", rec.SessionFile, e.file)
	}
}

// omp running with its session not known yet keeps the session last seen there.
func TestKeepsLastSeenSessionWhileUnknown(t *testing.T) {
	e := newEnv(t)
	e.lostAfterSeen("omp")
	e.holder("h1")
	e.pool(e.omp("t3", 4242, "/nothing-open", "omp"))
	e.check()
	if rec, ok := e.recorded("t3"); !ok || rec.SessionFile != e.file {
		t.Fatalf("record = %+v, %v; want the last seen session", rec, ok)
	}
}

// herdr being down is not an error, and changes nothing.
func TestHerdrUnavailable(t *testing.T) {
	for _, missing := range []string{"server.json", "ls.json"} {
		t.Run(missing, func(t *testing.T) {
			e := newEnv(t)
			e.lostAfterSeen("omp")
			must(t, os.Remove(filepath.Join(e.dir, "bin", missing)))
			if err := e.r.check(); err != nil {
				t.Fatalf("check: %v", err)
			}
			if got := e.sends(); len(got) != 0 {
				t.Fatalf("restored anyway: %q", got)
			}
			if _, ok := e.recorded("t3"); !ok {
				t.Fatal("record lost while herdr was down")
			}
		})
	}
}

func TestRestoreArgs(t *testing.T) {
	cases := []struct {
		argv []string
		want []string
	}{
		{[]string{"omp"}, []string{"omp", "--restore", "F"}},
		{[]string{"omp", "--auto-approve", "--model", "opus", "--resume", "/old.jsonl", "task text"}, []string{"omp", "--auto-approve", "--restore", "F"}},
		{[]string{"omp", "--fork", "/src.jsonl", "--approval-mode=write", "--profile", "work", "--thinking=low", "--allow-home"},
			[]string{"omp", "--approval-mode=write", "--profile", "work", "--allow-home", "--restore", "F"}},
	}
	for _, c := range cases {
		if got := restoreArgs(c.argv, "F"); !slices.Equal(got, c.want) {
			t.Errorf("restoreArgs(%q) = %q, want %q", c.argv, got, c.want)
		}
	}
	if got := shellQuote("it's"); got != `'it'\''s'` {
		t.Errorf("shellQuote = %s", got)
	}
}

// omp also holds its subagents' session files (<session>/<Name>.jsonl), possibly on lower fds than
// its own: only the main session counts, and with several, the one of its owner lock.
func TestSessionOfIgnoresSubagentFiles(t *testing.T) {
	e := newEnv(t)
	base := strings.TrimSuffix(e.file, ".jsonl")
	sub := filepath.Join(base, "DocGitHub.jsonl")
	changes := filepath.Join(base, "changes.jsonl")
	e.write("lsof-4242.out", "p4242\nf42\nn"+sub+"\nf43\nn"+changes+"\nf56\nn"+e.file+"\n")
	if got := e.r.sessionOf(&foreground{Pid: 4242, Argv: []string{"omp"}}); got != e.file {
		t.Fatalf("sessionOf = %q, want the main session %q", got, e.file)
	}
	other := filepath.Join(filepath.Dir(e.file), "2026-11-29T01-00-00-000Z_def.jsonl")
	lock := filepath.Join(e.dir, ".omp", "run", "session-owners", "abc.lock")
	e.write("lsof-4242.out", "p4242\nn"+other+"\nn"+lock+"\nn"+e.file+"\n")
	if got := e.r.sessionOf(&foreground{Pid: 4242, Argv: []string{"omp"}}); got != e.file {
		t.Fatalf("sessionOf = %q, want the owner lock's session %q", got, e.file)
	}
}
