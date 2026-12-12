# AgentLog setup for AI agents

Follow this document in order. The only client you run is `scripts/agentlog-agent.py` (Python 3 standard library, no pip packages). Do not write a custom script and do not call the HTTP API yourself.

Never print, log, or paste any of these: `AGENTLOG_ADMIN_PASSWORD`, a pairing code, a session cookie, or a collector token. Do not `cat` `config.json` and do not copy it into chat.

Placeholders below are generic. Substitute the server and names you were given. Do not invent a hostname or IP, and do not write a real private hostname or LAN address into the repo.

## Values you need

| Name | Where it goes | Example shape |
| --- | --- | --- |
| Server origin | `--server` or `AGENTLOG_SERVER` | `http://<agentlog-host>:<port>` |
| Collector name | `pair --name` | a stable machine label, one per host |
| Bot name | project bucket | kept exactly, Korean or English |
| Pairing code | `AGENTLOG_CODE` then `--code` | six digits from the Web UI |
| Admin password | `AGENTLOG_ADMIN_PASSWORD` only | never a command-line flag |

Use a pairing code when a person issued one in the Web UI. Otherwise they export `AGENTLOG_ADMIN_PASSWORD` in the environment before you start. If neither is available, stop and ask. Do not guess a password.

`<agentlog-host>` is the AgentLog host as reached from this machine: a LAN name, a Tailscale (or other reverse-proxy) name, or a public HTTPS name. The origin is always `http://<agentlog-host>:<port>` or `https://<agentlog-host>`. Plain `http` to a public host is refused unless you pass `--allow-insecure`. Loopback, RFC1918, and CGNAT addresses are accepted as private without that flag; still write them as `<agentlog-host>` in anything you commit.

## 1. Install the entrypoint

From a clone of this repository:

```sh
python3 scripts/agentlog-agent.py --help
```

From GitHub, after this file is on `main`:

```sh
install_dir="${HOME}/.local/bin"
mkdir -p "${install_dir}"
curl -fsSL https://raw.githubusercontent.com/Cybecho/agentlog/main/scripts/agentlog-agent.py -o "${install_dir}/agentlog-agent"
chmod 755 "${install_dir}/agentlog-agent"
```

The rest of this doc uses `agentlog-agent` for that installed command. From a clone, use `python3 scripts/agentlog-agent.py` in its place.

## 2. Pair

Set the origin once. Do not echo the password or the code.

```sh
export AGENTLOG_SERVER="http://<agentlog-host>:<port>"
```

UI pairing code:

```sh
agentlog-agent pair --server "${AGENTLOG_SERVER}" --name "<collector-name>" --code "${AGENTLOG_CODE}"
```

Automated pairing (no code). The command does this and does not print the code it receives:

1. `GET /api/v1/auth/status`
2. `POST /api/v1/auth/login` when the mode is `password` and there is no session yet
3. `GET /api/v1/collectors` and stop if the same collector name already exists
4. `POST /api/v1/pairing/codes` with `{"name":"<collector-name>","auto_approve":true}`
5. `POST /api/v1/pairing/register`

```sh
# AGENTLOG_ADMIN_PASSWORD is already in the environment. Do not echo it.
agentlog-agent pair --server "${AGENTLOG_SERVER}" --name "<collector-name>"
```

If that name is already registered and this machine's config holds its token, the command exits 0 and prints `already paired`. If the name exists but this machine has no token, it exits without creating a second collector. Run again with `--force` only when you were told to register an additional collector. Bots are not extra collectors.

Auth mode `none` skips login. Any other mode without an existing session stops with an error.

On success the command writes `config.json` as mode `0600` and prints `paired` plus `config_mode=0600`. It does not print the token. Default path: `$XDG_CONFIG_HOME/agentlog/config.json`, or `~/.config/agentlog/config.json`. Confirm the mode without reading the file:

```sh
python3 -c 'import os, pathlib; p=pathlib.Path.home()/".config"/"agentlog"/"config.json"; print(oct(p.stat().st_mode & 0o777))'
```

Expect `0o600`. If `XDG_CONFIG_HOME` is set, check that path instead.

## 3. Multi-bot buckets

Use one paired collector for the host. Each bot is a project bucket on that collector:

- `agent` is `grokbot` (or another non-empty agent id if you were told to use one)
- `project` is `grokbot/<bot_name>`

Keep `<bot_name>` exactly, including Korean, English, and spaces. The slash is a namespace, not a filesystem path. Do not strip `grokbot/`, do not take the last path segment, and do not put another slash inside the bot name. Names already used in this repository include `grokbot/빌더 봇` and `grokbot/Grok Bot`.

`outcome` on a session is `completed`, `failed`, or `incomplete`. Omit it to let the server infer. A free-text result is not an outcome value; the CLI stores that sentence as a redacted snippet instead.

If you do not have token counts, leave them at zero. The UI then shows 토큰 미집계 rather than a fake usage total.

## 4. Ingest

One activity:

```sh
agentlog-agent ingest \
  --agent grokbot \
  --project "grokbot/<bot_name>" \
  --title "<short activity title>" \
  --outcome completed
```

`--outcome` accepts `completed`, `failed`, or `incomplete`. Any other short sentence is redacted and stored as the snippet, and the enum is left empty.

JSON or JSONL (`agentlog.v2`), from a file or stdin:

```sh
agentlog-agent ingest --input activity.json
agentlog-agent ingest --input - < activity.jsonl
```

A JSONL stream may be one full ingest document per line, or bare session lines and event lines that the tool batches into one request. Session objects may include `"schema":"agentlog.v2"`.

Before the POST, the tool redacts API keys, tokens, bearer credentials, passwords, emails, and phone numbers, drops `system_prompt` / `messages` / `raw_transcript` fields, and refuses a title that is a system prompt. Do not put the raw system prompt, a transcript, or personal data into `title`, `snippet`, `project`, or `first_request`.

The command prints `ingest ok sessions=N events=M` and nothing from the payload.

## 5. Heartbeat

The server marks a collector `delayed` after 120 seconds without a heartbeat or ingest (the default `delayed_threshold_sec`). Send a heartbeat every 90 seconds so the collector stays `online`.

One shot:

```sh
agentlog-agent heartbeat
```

A supervised loop holds a pid-file lock (`$XDG_STATE_HOME/agentlog/heartbeat.pid`, or `~/.local/state/agentlog/heartbeat.pid`) so a second loop exits instead of doubling up:

```sh
agentlog-agent heartbeat --loop --interval 90
```

Prefer a user systemd service so the loop survives this session. `systemctl --user` must work; then:

```sh
mkdir -p "${HOME}/.config/systemd/user"
cat > "${HOME}/.config/systemd/user/agentlog-heartbeat.service" <<'EOF'
[Unit]
Description=AgentLog collector heartbeat

[Service]
Type=simple
ExecStart=%h/.local/bin/agentlog-agent heartbeat --loop --interval 90
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
EOF
systemctl --user daemon-reload
systemctl --user enable --now agentlog-heartbeat.service
```

If you installed the script only inside a clone, point `ExecStart` at `python3` and the clone's `scripts/agentlog-agent.py` with the same flags. Do not put `AGENTLOG_ADMIN_PASSWORD` in the unit. Heartbeat uses the token already stored in `config.json`. The user service sees the same home directory as the default config path. If pairing used `XDG_CONFIG_HOME`, set that variable in the unit as well.

If systemd is unavailable, cron once a minute still stays under the 120 second threshold:

```cron
* * * * * "${HOME}/.local/bin/agentlog-agent" heartbeat
```

Do not run cron and `--loop` together. An interval of 120 seconds or more is rejected unless you pass `--allow-slow-interval` because the server's delayed threshold was raised.

## 6. Verify

Verification is read-only. It uses the admin session (`AGENTLOG_ADMIN_PASSWORD`, or auth mode `none`) and checks three things for the server's local calendar date: collector `status` is `online`, the journal has at least one matching block, and the projects view shows the bucket. It prints status, a block count, and project names. It does not print snippets, tokens, or cookies.

```sh
agentlog-agent verify --agent grokbot --project "grokbot/<bot_name>"
```

Omit `--date` to use today's date in the server timezone (`GET /api/v1/settings`, default `Asia/Seoul`). Pass `--date YYYY-MM-DD` when you need a specific server-local day.

Exit 0 prints `verify ok`. Any other exit code means the collector is not online or today's journal/projects do not show this bot yet. Fix the earlier step and run verify again. Do not paste `config.json` into the reply.

## Done

Reply with only:

- collector id and `status` (expect `online`)
- `journal_blocks` and the date
- project names that were visible

Do not include the server password, pairing code, cookie, collector token, or config file.
