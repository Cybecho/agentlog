# AgentLog

> 여러 기기에서 돌아가는 AI 코딩 에이전트(Claude Code, Codex, Hermes, Antigravity, Pi/OMP, 그리고 파일을 남기지 않는 grokbot 등)의 작업을
> 한 곳에 모아 **기기 상태 대시보드 · 주간 캘린더 · 작업일지**로 보여 주는 셀프호스팅 도구입니다.

**English summary** — AgentLog is a self-hosted, infrastructure-neutral work journal for AI coding agents
running on many machines, including agents with no local log files (such as grokbot) that POST `agentlog.v2` events directly. A tiny edge CLI (`agentlog`) scans local agent session logs, extracts only
sanitized metadata (tokens, tools, touched files — never full transcripts), and ships them to a central
Go server (`agentlog-server`, single static binary + SQLite + embedded Web UI). The Web UI shows device
health, a weekly calendar of work blocks per agent, and a daily journal with optional LLM summaries
via any OpenAI-compatible endpoint. Runs anywhere OCI containers run: Docker, Podman, Quadlet, Portainer.

---

## 온보딩

서버를 띄운 뒤, 누가 수집기를 붙이는지에 따라 둘 중 하나를 따르세요.

### Option A — PC / CLI 사용자

기존 `curl` 한 줄 설치와 페어링입니다. Web UI의 **페어링·기기**에서 기기 이름과 색상을 선택하고 사전 승인 코드를 발급하세요. 엣지 기기 터미널에서 화면의 명령을 복사해 실행합니다.

```sh
curl -fsSL https://agentlog.example.com/install.sh | sh -s -- <CODE>
```

서버에서 스크립트를 제공하지 않는 경우 GitHub 원본을 사용할 수 있습니다.

```sh
curl -fsSL https://raw.githubusercontent.com/Cybecho/agentlog/main/scripts/install.sh | sh -s -- --server https://agentlog.example.com --code <CODE>
```

Windows PowerShell에서는 다음을 실행합니다.

```powershell
$env:AGENTLOG_CODE="<CODE>"; irm https://agentlog.example.com/install.ps1 | iex
```

설치 프로그램은 체크섬을 확인하고 페어링, 진단, 전체 백필 및 5분 주기 수집을 설정합니다. GitHub 원본 PowerShell 스크립트에는 `$env:AGENTLOG_SERVER`도 지정하세요. 사전 승인을 해제했다면 Web UI에서 기기를 승인한 후 백필을 다시 실행하세요. `--no-backfill`, `--no-timer` 등으로 단계를 생략할 수 있습니다 (PowerShell: `-NoBackfill`, `-NoTimer`). 공개 HTTP 서버가 필요한 경우에만 `--allow-insecure`를 사용하세요.

### Option B — AI 에이전트 사용자 (Grok Bot / 비파일 에이전트)

Just give your AI agent this doc link (`docs/AGENT_SETUP.md`) or paste the prompt below.

Grok Bot처럼 세션 파일을 남기지 않는 에이전트는 API를 역분석하거나 수집 스크립트를 새로 작성하지 않습니다. 공식 엔트리포인트 `scripts/agentlog-agent.py`가 페어링, 설정, 적재, 하트비트, 검증을 수행합니다.

- 절차서: [docs/AGENT_SETUP.md](docs/AGENT_SETUP.md)
- https://github.com/Cybecho/agentlog/blob/main/docs/AGENT_SETUP.md

프롬프트의 `<agentlog-host>`, `<port>`, `<collector-name>`, `<bot_name>`만 실제 값으로 바꾼 뒤 전달하세요. 관리자 비밀번호와 페어링 코드는 채팅에 붙이지 말고, 에이전트 환경 변수의 `AGENTLOG_ADMIN_PASSWORD` 또는 `AGENTLOG_CODE`로만 넘기세요.

```text
Set up AgentLog for this bot by following https://github.com/Cybecho/agentlog/blob/main/docs/AGENT_SETUP.md (in a clone: docs/AGENT_SETUP.md). Use only scripts/agentlog-agent.py. Do not write a custom client or call the HTTP API yourself.

Server: http://<agentlog-host>:<port>
Collector name: <collector-name>
Bot name: <bot_name>

Rules:
- Keep <bot_name> exactly, including Korean or English and spaces.
- Send agent "grokbot" and project "grokbot/<bot_name>" (one slash; it is a namespace, not a file path).
- Never print AGENTLOG_ADMIN_PASSWORD, the pairing code, the session cookie, or the collector token. Never cat or upload config.json.
- Do not put system prompts, secrets, tokens, passwords, or personal data in titles or snippets.
- One collector covers every bot. Do not pair again for each bot, and do not pass --force unless I say so.

Steps:
1. Install scripts/agentlog-agent.py with the curl command in the doc, or run python3 scripts/agentlog-agent.py from a clone.
2. Pair with --name "<collector-name>". If AGENTLOG_CODE is a 6-digit code, pass --code "$AGENTLOG_CODE". Otherwise I will export AGENTLOG_ADMIN_PASSWORD in the environment and you run pair without --code.
3. Ingest one short activity: --agent grokbot --project "grokbot/<bot_name>" --title "<short title>" --outcome completed (or failed or incomplete).
4. Install the 90-second heartbeat from the doc (systemd user service, or the cron fallback) and send one heartbeat.
5. Run verify. Reply with only the collector status, the journal block count, and the project names.
```

## 아키텍처

```
 ┌───────── edge (각 기기) ─────────┐            ┌──────────── central ────────────┐
 │ ~/.claude  ~/.codex  hermes ...  │            │ agentlog-server (Go, static)    │
 │        │  scan (5분 timer)        │  HTTPS     │  ├─ /api/v1/ingest  (Bearer)    │
 │        ▼                         │  Bearer    │  ├─ 블록 롤업 · 이상 탐지         │
 │ agentlog ─ outbox(SQLite) ───────┼──────────► │  ├─ LLM 요약 (선택, OpenAI 호환)  │
 │   heartbeat / runtime health     │            │  ├─ SQLite (/data)              │
 └──────────────────────────────────┘            │  └─ Web UI (embed)              │
                                                  └─────────────────────────────────┘
```

- **엣지**: 런타임별 어댑터가 세션 메타데이터와 사용량 이벤트를 정규화(`pkg/protocol`), 로컬 outbox에 쌓았다가 ACK 받으면 비웁니다. 네트워크가 끊겨도 나중에 백필됩니다.
- **중앙**: 부모·자식 스레드를 하나의 작업 블록으로 롤업하고(idle gap 기준), 결정적 블록 ID로 중복 없이 갱신합니다.
- **Web UI**: 캘린더 · 일지 · 인프라/프로젝트 간트 타임라인 · 프로젝트/폴더 탐색 · 통계 · 페어링·기기 · 설정. 프로젝트는 기본적으로 이름의 대소문자를 무시해 합치며 인프라별 분리도 가능합니다. 폴더 정보는 기존 수집 기록의 변경 파일을 기준으로 하므로 기록이 없는 작업은 표시되지 않습니다.

## 지원 런타임

| 런타임 | 에이전트 ID | 수집 내용 | 비고 |
| --- | --- | --- | --- |
| Claude Code | `claude` | 세션·서브에이전트, 토큰(캐시 포함), 도구, 변경 파일 | 자식 스레드 롤업 |
| OpenAI Codex CLI | `codex` | 세션, 토큰(reasoning 포함), 도구 | |
| Hermes | `hermes` | 세션, 누계 토큰, 게이트웨이 태그 | 누계 모드 |
| Antigravity | `antigravity` | 세션, 토큰, 도구 | |
| GitHub Copilot CLI | `copilot` | 세션, 토큰(캐시·reasoning 포함), 도구 | |
| Pi / OMP | `pi`, `omp` | 세션, 토큰, 도구 | OMP는 Pi 계열 런타임 |
| Grokbot 등 비파일 에이전트 | `grokbot` (임의 문자열 가능) | 직접 전송한 세션·토큰·도구 | 로컬 로그 스캐너 없음. `POST /api/v1/ingest` |

OpenBot이 Claude·Codex·Antigravity·Copilot으로 실행한 세션은 `gateway: "openbot"`으로 표시하고 프로젝트를 `OpenBot · <봇 이름>`으로 적습니다. 통계 / BI의 **OpenBot 모델별 사용량**에서 실제로 쓴 모델을 볼 수 있습니다. 봇 이름과 첫 요청은 `~/.config/OpenBot/openbot.db`를 읽기 전용으로 열어 확인합니다.

원문 대화는 보내지 않습니다. 첫 요청 · 마지막 응답 꼬리 같은 짧은 근거만 정제(secret 마스킹)되어 전송됩니다.

## 파일 없는 에이전트 직접 수집 (`grokbot`)

Claude/Codex처럼 세션 파일을 남기지 않는 에이전트는 엣지 스캐너 없이 `agentlog.v2` 페이로드를 `POST /api/v1/ingest`로 보내면 됩니다. `agent`는 허용 목록이 아닙니다. 비어 있지 않은 문자열이면 저장되고, 캘린더·일지·타임라인·프로젝트·통계에서 그 이름으로 집계됩니다. Web UI는 `grokbot`을 필터·배지·런타임 목록에 포함합니다.

에이전트에게 맡길 때는 [docs/AGENT_SETUP.md](docs/AGENT_SETUP.md)의 `scripts/agentlog-agent.py`를 쓰세요. 아래 `curl`은 그 도구가 보내는 본문 예시입니다.

7개 서브봇은 모두 `agent: "grokbot"`으로 보내고, 봇 이름은 `project: "grokbot/<bot_name>"`에 그대로 둡니다. 예: `grokbot/Grok Bot`, `grokbot/빌더 봇`, `grokbot/SOS House`, `grokbot/재무 봇`, `grokbot/커리어 봇`, `grokbot/콘텐츠 발행 봇`, `grokbot/시스템선생`. 슬래시는 경로가 아니라 네임스페이스입니다. 서버는 `grokbot/`를 자르거나 `(미지정)`으로 합치지 않습니다. 토큰·도구 텔레메트리가 없으면 카운터를 0으로 두고, 화면에는 `0 tokens` 대신 `토큰 미집계`로 표시합니다. `outcome`은 `completed` / `failed` / `incomplete`이며, 생략하면 서버가 추론합니다.

기기 페어링으로 받은 Bearer 토큰이 필요합니다. `event_ts`, `started_at`, `last_activity_at`는 UTC epoch 초입니다.

```sh
curl -sS -X POST "$AGENTLOG_URL/api/v1/ingest" \
  -H "Authorization: Bearer $AGENTLOG_TOKEN" \
  -H "Content-Type: application/json" \
  -d @- <<'JSON'
{
  "schema": "agentlog.v2",
  "sessions": [
    {
      "schema": "agentlog.v2",
      "agent": "grokbot",
      "thread_id": "builder-1",
      "source_seq": 1,
      "project": "grokbot/빌더 봇",
      "title": "배포 체크리스트를 정리함",
      "outcome": "completed",
      "started_at": 1765288920,
      "last_activity_at": 1765294870
    },
    {
      "schema": "agentlog.v2",
      "agent": "grokbot",
      "thread_id": "finance-1",
      "source_seq": 1,
      "project": "grokbot/재무 봇",
      "title": "이번 주 지출 질의",
      "outcome": "incomplete",
      "started_at": 1765290000,
      "last_activity_at": 1765290300
    }
  ],
  "events": [
    {
      "agent": "grokbot",
      "thread_id": "builder-1",
      "source_event_id": "builder-1",
      "event_ts": 1765294870,
      "model": "grok-4",
      "tokens": {"input": 0, "output": 0, "cache_read": 0, "cache_write": 0, "reasoning": 0}
    },
    {
      "agent": "grokbot",
      "thread_id": "finance-1",
      "source_event_id": "finance-1",
      "event_ts": 1765290300,
      "tokens": {"input": 0, "output": 0, "cache_read": 0, "cache_write": 0, "reasoning": 0}
    }
  ]
}
JSON
```

같은 `source_event_id`를 다시 보내면 그 이벤트가 갱신됩니다. 부모 스레드는 `parent_ref`로 묶고, 서버가 유휴 간격과 로컬 자정을 기준으로 작업 블록을 만듭니다. 나머지 서브봇(`grokbot/Grok Bot`, `grokbot/SOS House`, `grokbot/커리어 봇`, `grokbot/콘텐츠 발행 봇`, `grokbot/시스템선생`)도 같은 형식으로 각 `thread_id`와 `project`만 바꿔 보내면 됩니다.

## 서버 설치

### Podman / Docker

```sh
git clone https://github.com/Cybecho/agentlog && cd agentlog
cp .env.example .env            # AGENTLOG_ADMIN_PASSWORD 변경!
mkdir -p data && sudo chown 65532:65532 data   # distroless nonroot uid
docker compose up -d            # 또는: podman compose up -d
# → http://localhost:8080
```

직접 빌드: `make container-build` (Podman 있으면 Podman, 없으면 Docker 사용).
단일 컨테이너:

```sh
podman run -d --name agentlog -p 8080:8080 \
  --env-file .env -v agentlog-data:/data \
  ghcr.io/cybecho/agentlog-server:latest
```

### Podman Quadlet (systemd)

`deploy/quadlet/`의 `agentlog.container`, `agentlog.volume`을 `/etc/containers/systemd/`에 복사 후
`systemctl daemon-reload && systemctl start agentlog`. Proxmox LXC, 로컬 레지스트리, 자동 업데이트,
SQLite 백업 타이머는 [deploy/quadlet/README.md](deploy/quadlet/README.md)를 참고하세요.

### 소스에서

```sh
make build          # bin/agentlog-server, bin/agentlog
make run-server     # 127.0.0.1:8080, ./data
make test-race
```

## 엣지 CLI 사용법

[Releases](https://github.com/Cybecho/agentlog/releases)에서 OS/아키텍처에 맞는 `agentlog` 바이너리를 받습니다
(linux/darwin/windows × amd64/arm64).

1. Web UI → **페어링·기기** → **6자리 페어링 코드 발급**
2. 엣지 기기에서:
   ```sh
   agentlog pair https://agentlog.example.com 123456
   ```
3. Web UI의 **승인 대기** 목록에서 이름·색상을 지정해 **승인** (자동 승인: `AGENTLOG_AUTO_APPROVE_PAIRING=true`)
4. 주기 수집 등록 — Linux는 `deploy/systemd/`의 user 타이머(5분 주기):
   ```sh
   cp deploy/systemd/agentlog-scan.{service,timer} ~/.config/systemd/user/
   systemctl --user daemon-reload && systemctl --user enable --now agentlog-scan.timer
   loginctl enable-linger "$USER"
   ```

| 명령 | 설명 |
| --- | --- |
| `agentlog pair <url> <code>` | 서버에 기기 등록, 토큰 저장 |
| `agentlog scan --once` | 한 번 스캔·업로드 (타이머가 호출) |
| `agentlog status` | 연결 상태 · 마지막 ACK · outbox 대기 건수 |
| `agentlog doctor` | 런타임 경로 감지 · 파싱 시험 |

### 과거 이력 백필

```sh
agentlog scan --once --full              # 전체 이력 재스캔
agentlog scan --once --since 2026-08-13  # 지정한 날짜부터 재스캔
```

Hermes의 누적 사용량은 활동 날짜별로 자동 배분됩니다. 기존 데이터는 중복 전송을 방지하며 갱신합니다.

토큰이 유출되면 Web UI에서 **토큰 재발급(rotate)** 또는 **폐기(revoke)** 하세요.

## 설정

| 환경 변수 | 기본값 | 설명 |
| --- | --- | --- |
| `AGENTLOG_LISTEN_ADDR` | `:8080` | 서버 리슨 주소 |
| `AGENTLOG_DATA_DIR` | `/data` | SQLite 저장 경로 |
| `AGENTLOG_AUTH_MODE` | `password` | `password` · `proxy` · `none` |
| `AGENTLOG_ADMIN_PASSWORD` | — | `password` 모드 관리자 비밀번호 |
| `AGENTLOG_PROXY_USER_HEADER` | `X-Forwarded-User` | `proxy` 모드에서 신뢰할 사용자 헤더 |
| `AGENTLOG_AUTO_APPROVE_PAIRING` | `false` | 페어링 즉시 승인 |

타임존(기본 `Asia/Seoul`), idle gap, 지연/오프라인/outbox 임계값, LLM 요약(Base URL · API Key · Model ·
스케줄 hourly/daily/manual · 스니펫 포함 여부 · 커스텀 프롬프트)은 Web UI **설정** 탭에서 바꿉니다.
API Key는 저장 후 다시 표시되지 않으며, 비워 두고 저장하면 기존 키가 유지됩니다.

Web UI **설정 → 보안 · 관리자 비밀번호 변경**에서 현재 비밀번호를 입력해 변경할 수 있습니다. 분실했다면 서버를 중지하고 같은 데이터 디렉터리와 환경 설정으로 `agentlog-server --reset-password`를 실행하세요. 저장된 비밀번호가 삭제되고 `AGENTLOG_ADMIN_PASSWORD`가 다시 적용됩니다. 컨테이너라면 동일한 데이터 볼륨과 환경 변수를 연결해 해당 명령을 실행한 뒤 서버를 재시작하세요.

## 보안 · 인프라 중립

- **최소 수집**: 원문 대화 · 비밀값은 전송하지 않습니다. 엣지에서 정제된 메타데이터만 나갑니다.
- **기기별 Bearer 토큰**: 페어링·재발급 시 한 번만 표시되며, rotate/revoke로 즉시 교체·차단할 수 있습니다.
- **관리 UI 인증**: 내장 비밀번호 로그인 또는 신뢰된 리버스 프록시(SSO) 헤더.
- **컨테이너 하드닝**: distroless `nonroot`, 정적 바이너리, read-only rootfs, `cap_drop: ALL`.
- **인프라 중립**: 특정 클라우드·VPN·프록시에 의존하지 않습니다. 단일 바이너리 + SQLite 파일 하나로 어디서나 동작하며,
  Docker/Podman/Quadlet/Portainer/Kubernetes 어디에도 올릴 수 있습니다. 외부 노출 시에는 TLS 리버스 프록시를 앞에 두세요.
- Web UI의 캘린더는 FullCalendar를 CDN에서 불러오며, 차단·오프라인 환경에서는 내장 주간 타임라인으로 자동 폴백합니다.

## 라이선스

[MIT](LICENSE)
