# AgentLog on Proxmox LXC + Podman Quadlet

이 가이드는 **Proxmox unprivileged LXC** 안에서 Podman Quadlet으로 AgentLog 서버를 운영하고,
로컬 OCI 레지스트리(예: Zot)에서 이미지를 자동 갱신하는 구성을 설명합니다.
모든 호스트명·주소는 플레이스홀더입니다. 자신의 환경 값으로 바꾸세요.

| 플레이스홀더 | 의미 |
| --- | --- |
| `registry.example.local:5000` | 로컬 Zot(또는 다른 OCI) 레지스트리 |
| `https://agentlog.example.com` | 리버스 프록시 뒤 AgentLog 공개 URL |

## 1. LXC 준비 (Proxmox 호스트)

```sh
# 컨테이너 ID 예: 120 — unprivileged + nesting + keyctl (Podman 필수)
pct set 120 --features nesting=1,keyctl=1
pct start 120
```

LXC 안에서 (Debian/Ubuntu 기준):

```sh
apt update && apt install -y podman uidmap fuse-overlayfs
podman --version   # Quadlet은 Podman 4.4+ 필요 (HealthOnFailure 등은 4.6+)
```

## 2. 로컬 레지스트리 신뢰 설정

Zot이 TLS 없이 동작한다면 LXC에서 insecure 레지스트리로 등록합니다
(가능하면 사설 CA로 TLS를 쓰는 편이 좋습니다).

```toml
# /etc/containers/registries.conf.d/50-local.conf
[[registry]]
location = "registry.example.local:5000"
insecure = true
```

빌드 머신에서 이미지 푸시:

```sh
make container-push REGISTRY=registry.example.local:5000
```

## 3. 유닛 설치

rootful(권장: LXC 자체가 이미 격리 경계):

```sh
install -d /etc/containers/systemd /root/.config/agentlog
cp agentlog.container agentlog.volume /etc/containers/systemd/
cp ../../.env.example /root/.config/agentlog/agentlog.env
chmod 600 /root/.config/agentlog/agentlog.env   # 비밀번호 수정!
systemctl daemon-reload
systemctl start agentlog.service
systemctl status agentlog.service
```

rootless로 운영하려면 `~/.config/containers/systemd/`에 복사하고
`systemctl --user ...` + `loginctl enable-linger <user>`를 사용하세요.
`EnvironmentFile=%h/...`의 `%h`는 해당 사용자 홈으로 해석됩니다.

> Quadlet 파일을 `systemctl enable` 하지 않습니다. `[Install]` 섹션이 생성기를 통해 자동 반영됩니다.

## 4. 자동 업데이트

`AutoUpdate=registry` 라벨이 붙은 컨테이너는 레지스트리의 `:latest` 다이제스트가 바뀌면 재시작됩니다.

```sh
systemctl enable --now podman-auto-update.timer   # 기본: 매일 자정
podman auto-update --dry-run                       # 수동 확인
```

헬스체크(`HealthCmd=/agentlog-server --healthcheck`)가 실패하면 자동 업데이트가 이전 이미지로 롤백합니다.

## 5. SQLite 백업 타이머

데이터는 `agentlog-data` 볼륨의 SQLite 파일입니다. WAL 모드에서도 일관된 스냅샷을 얻도록
`sqlite3 .backup`을 쓰거나, 서버를 잠시 멈추지 않고 파일 복사를 하려면 WAL 파일까지 함께 복사해야 합니다.
아래는 볼륨을 읽기 전용으로 마운트해 매일 압축 백업하는 예시입니다.

```ini
# /etc/systemd/system/agentlog-backup.service
[Unit]
Description=AgentLog SQLite backup

[Service]
Type=oneshot
ExecStart=/usr/bin/podman run --rm \
  -v agentlog-data:/data:ro \
  -v /var/backups/agentlog:/backup \
  docker.io/library/alpine:3 \
  sh -c 'apk add --no-cache sqlite >/dev/null && \
         for f in /data/*.db; do sqlite3 "$f" ".backup /backup/$(basename $f).$(date +%%F).db"; done && \
         find /backup -name "*.db" -mtime +14 -delete'
```

```ini
# /etc/systemd/system/agentlog-backup.timer
[Unit]
Description=Daily AgentLog backup

[Timer]
OnCalendar=*-*-* 03:30:00
Persistent=true

[Install]
WantedBy=timers.target
```

```sh
install -d /var/backups/agentlog
systemctl daemon-reload && systemctl enable --now agentlog-backup.timer
```

Proxmox 쪽에서는 LXC 자체를 vzdump/PBS로 함께 백업하면 이중 보호가 됩니다.

## 6. 리버스 프록시

외부 노출 시 TLS 종단 리버스 프록시(Caddy, Traefik, nginx 등) 뒤에 두고
`https://agentlog.example.com` → `http://<lxc>:8080`으로 전달하세요.
`AGENTLOG_AUTH_MODE=proxy`를 쓸 때는 프록시가 클라이언트가 보낸
`AGENTLOG_PROXY_USER_HEADER` 헤더를 **반드시 제거 후 재설정**해야 합니다.
