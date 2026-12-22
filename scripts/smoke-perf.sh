#!/usr/bin/env bash
# smoke-perf.sh —— 本地回环性能冒烟（CI-only：用户约束本地不 build）。
# 32 MiB 随机文件 ingest --copy 后启动真实节点，经 QUIC 直连 pull（chunk.v1 并发分块），
# 断言整文件 sha=ok，并打印吞吐读数；不设硬性阈值，避免 CI 抖动误报。
set -uo pipefail
cd "$(dirname "$0")/.."

if [ -z "${CI:-}" ] && [ "${E2E_ALLOW_LOCAL:-0}" != "1" ]; then
  echo "smoke-perf.sh: 本地不 build / 不跑性能冒烟（CI-only 约束）；请在 GitHub Actions 里运行。" >&2
  exit 2
fi

WORK="$(mktemp -d)"
BIN="$WORK/p2pdrive"
PID=""
cleanup() {
  if [ -n "$PID" ]; then
    kill "$PID" 2>/dev/null || true
    wait "$PID" 2>/dev/null || true
  fi
  rm -rf "$WORK"
}
trap cleanup EXIT

echo "== perf smoke: build =="
go build -o "$BIN" ./cmd/p2pdrive

free_port() {
  node -e 'const s=require("net").createServer();s.listen(0,"127.0.0.1",()=>{const p=s.address().port;s.close(()=>process.stdout.write(String(p)))})'
}

json_get() {
  node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>{const j=JSON.parse(s);const v=String(process.argv[1]).split(".").reduce((o,k)=>(o==null?o:o[k]),j);process.stdout.write(v==null?"":String(v))})' "$1"
}

urlencode() {
  node -e 'process.stdout.write(encodeURIComponent(process.argv[1]))' "$1"
}

SIZE=33554432 # 32 MiB
SRC="$WORK/perf.bin"
STORE="$WORK/store"
OUT="$WORK/out"
mkdir -p "$STORE" "$OUT"
head -c "$SIZE" /dev/urandom >"$SRC"
WANT_SHA="$(sha256sum "$SRC" | awk '{print $1}')"

echo "== perf smoke: ingest --copy ($SIZE bytes) =="
"$BIN" ingest "$SRC" --storage "$STORE" --collection perf --path data/perf.bin --copy >"$WORK/ingest.out" 2>"$WORK/ingest.err"
if [ $? -ne 0 ]; then
  echo "FAIL: ingest: $(cat "$WORK/ingest.err")" >&2
  exit 1
fi

API="127.0.0.1:$(free_port)"
"$BIN" serve --storage "$STORE" --api "$API" --signal "" --listen 127.0.0.1:0 >"$WORK/serve.log" 2>&1 &
PID=$!
NODE_JSON=""
DIRECT=""
for _ in $(seq 1 120); do
  if NODE_JSON="$(curl -fsS "http://$API/api/node" 2>/dev/null)"; then
    DIRECT="$(printf '%s' "$NODE_JSON" | json_get directAddr)"
    [ -n "$DIRECT" ] && break
  fi
  sleep 0.1
done
if [ -z "$DIRECT" ]; then
  echo "FAIL: serve did not report directAddr: $(tail -c 1200 "$WORK/serve.log")" >&2
  exit 1
fi
NODE_ID="$(printf '%s' "$NODE_JSON" | json_get nodeId)"
TOKEN="$("$BIN" token --storage "$STORE" --scope perf --signal "" --ttl 1h | sed -n 's/^token: //p')"
INVITE="p2pdrive://$NODE_ID?t=$(urlencode "$TOKEN")&d=$(urlencode "$DIRECT")"

echo "== perf smoke: pull (quic direct, chunk.v1) =="
T0="$(date +%s%3N)"
if ! "$BIN" pull "$INVITE" perf/data/perf.bin --out "$OUT" --proto quic >"$WORK/pull.out" 2>"$WORK/pull.err"; then
  echo "FAIL: pull: $(cat "$WORK/pull.err")" >&2
  exit 1
fi
T1="$(date +%s%3N)"
GOT="$OUT/perf/data/perf.bin"
if [ ! -f "$GOT" ] || [ "$(sha256sum "$GOT" | awk '{print $1}')" != "$WANT_SHA" ] || ! grep -q 'sha=ok' "$WORK/pull.out"; then
  echo "FAIL: pull output mismatch: $(cat "$WORK/pull.out")" >&2
  exit 1
fi

ELAPSED_MS=$((T1 - T0))
[ "$ELAPSED_MS" -lt 1 ] && ELAPSED_MS=1
MIBPS="$(node -e 'const size=Number(process.argv[1]), ms=Number(process.argv[2]);process.stdout.write((size/1048576/(ms/1000)).toFixed(1))' "$SIZE" "$ELAPSED_MS")"
echo "PASS: perf smoke — $((SIZE / 1048576)) MiB pull in ${ELAPSED_MS} ms (~${MIBPS} MiB/s, loopback quic, chunk.v1, sha=ok)"