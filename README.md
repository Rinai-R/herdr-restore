# herdr-restore

Starts omp again in herdr terminals after herdr-core loses its programs.

When herdr-core's holder process ends (`hc server stop`, a crash, a reboot), terminals started with `keep` come back as a fresh shell, and every omp that ran in them is gone. herdr-restore puts each one back on its own session, in the same terminal.

## How it works

Every 30 seconds it records, for each herdr terminal running omp:

- the omp session file (the one omp holds open, or the one named by `--resume`/`--restore`);
- omp's command line and working directory;
- the variables listed in `--keep-env` from omp's environment;
- the herdr holder the terminal runs under (`hc server status`).

Later, a terminal is restored when **both** hold:

- the holder recorded for it is no longer running;
- the terminal is back at a bare shell, with nothing running inside it.

To restore it, herdr-restore types this into the terminal:

```sh
cd <dir> && env <kept vars> omp <kept flags> --restore <session file>
```

`omp --restore` resumes the session and also continues the turn and subagents that were interrupted. Only these flags are carried over: `--auto-approve`, `--allow-home`, `--approval-mode`, `--profile`. The task prompt, `--resume`/`--fork`, and `--model`/`--thinking` are dropped; the session file already keeps the model.

A terminal is not restored, and its record is dropped, when:

- omp ended while its holder was still running (someone quit it);
- something is running in the shell;
- the session file no longer exists;
- the session is open in another terminal, or in any process (lsof on the session file and its `~/.omp/run/session-owners/<id>.lock`).

If sending the command fails, the record is kept and the next check tries again. Records live in `~/.local/state/herdr-restore/sessions.json`, so herdr-restore restarting (a reboot) does not lose them.

`hc server restart` keeps programs running, so it does not need any of this.

### Limits

- omp holds its session file open only after its first write. Until then, a terminal is recognized only when omp's command line names the session (`--resume`/`--restore`). If you switch sessions inside omp (`/resume`, `/new`) and have not sent anything yet, the terminal keeps the session last seen there.
- Environment values are read from `ps -E`, which separates variables with spaces. A value is read up to the next `NAME=` word, and a `NAME=` word in omp's arguments can be taken for the variable when the environment lacks it.
- Kept variables are written to the state file (mode 0600) and typed into the shell, so they land in its history. Do not put secrets in `--keep-env`.
- The holder recorded is the one `hc server status` reports as current. With several live holders, a terminal under an older holder that dies is treated as quit and not restored. This can only miss a restore, never cause a wrong one.
- Only the main session file counts (`sessions/<project>/<time>_<id>.jsonl`). Subagent sessions that omp holds open are ignored.

## Install

```sh
make build
scripts/install-launchd.sh
```

Options are passed to the installer as environment variables:

- `HERDR_RESTORE_KEEP_ENV`: which variables of omp's environment to start it with again, comma separated; `NAME*` matches a prefix. Default `PATH`. Add whatever your omp sessions depend on, e.g. `PATH,ANTHROPIC_BASE_URL`.
- `HERDR_RESTORE_NOTIFY`: a shell command that receives the list of restored terminals on stdin, e.g. `terminal-notifier -title herdr-restore`. Default none: restores are only logged.

```sh
HERDR_RESTORE_KEEP_ENV='PATH,ANTHROPIC_BASE_URL' \
HERDR_RESTORE_NOTIFY='terminal-notifier -title herdr-restore' \
  scripts/install-launchd.sh
```

```sh
bin/herdr-restore status   # the session recorded for each terminal
bin/herdr-restore --once   # one check, then exit
```

Log: `~/.local/state/herdr-restore/daemon.log`.
