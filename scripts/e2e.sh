#!/usr/bin/env bash
# e2e.sh —— 三条黄金链路（List / Pull / BrowserSave）的端到端编排。
# 只在 CI 里跑（用户 2026-12-22 约束：本地不 build）；由 workflow ci 的 `e2e` job 调用。
# 用法：bash scripts/e2e.sh [all|list|pull|browsersave]
set -uo pipefail
cd "$(dirname "$0")/.."
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"

if [ -z "${CI:-}" ] && [ "${E2E_ALLOW_LOCAL:-0}" != "1" ]; then
  echo "e2e.sh: 本地不 build / 不跑 e2e（CI-only 约束）；请在 GitHub Actions 的 ci › e2e job 里运行。" >&2
  exit 2
fi

MODE="${1:-all}"
WORK="$(mktemp -d)"
BIN="$WORK/p2pdrive"
PIDS=()
cleanup() {
  for p in "${PIDS[@]:-}"; do
    [ -n "$p" ] && kill "$p" 2>/dev/null || true
  done
  wait 2>/dev/null || true
  rm -rf "$WORK"
}
trap cleanup EXIT

echo "== build =="
go build -o "$BIN" ./cmd/p2pdrive

PASS=0
FAIL=0

pass() {
  echo "PASS: $*"
  PASS=$((PASS + 1))
}
fail() {
  echo "FAIL: $*" >&2
  FAIL=$((FAIL + 1))
}

finish() {
  echo "== e2e summary: pass=$PASS fail=$FAIL (mode=$MODE) =="
  if [ "$FAIL" -ne 0 ] || [ "$PASS" -eq 0 ]; then
    return 1
  fi
  return 0
}

free_port() {
  node -e 'const s=require("net").createServer();s.listen(0,"127.0.0.1",()=>{const p=s.address().port;s.close(()=>process.stdout.write(String(p)))})'
}

json_get() {
  node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>{const j=JSON.parse(s);const v=String(process.argv[1]).split(".").reduce((o,k)=>(o==null?o:o[k]),j);process.stdout.write(v==null?"":String(v))})' "$1"
}

urlencode() {
  node -e 'process.stdout.write(encodeURIComponent(process.argv[1]))' "$1"
}

make_invite() { # node_id token direct
  printf 'p2pdrive://%s?t=%s&d=%s' "$1" "$(urlencode "$2")" "$(urlencode "$3")"
}

SRC_PID=""
SRC_PORT=""
SRC_NODE_ID=""
SRC_DIRECT=""

stop_source() {
  if [ -n "$SRC_PID" ]; then
    kill "$SRC_PID" 2>/dev/null || true
    wait "$SRC_PID" 2>/dev/null || true
    SRC_PID=""
  fi
}

start_source_node() { # storage logfile
  local store="$1" log="$2" port nodejson="" direct=""
  port="$(free_port)"
  "$BIN" serve --storage "$store" --api "127.0.0.1:$port" --signal "" --listen 127.0.0.1:0 >"$log" 2>&1 &
  SRC_PID=$!
  PIDS+=("$SRC_PID")
  SRC_PORT="$port"
  for _ in $(seq 1 120); do
    if nodejson="$(curl -fsS "http://127.0.0.1:$port/api/node" 2>/dev/null)"; then
      direct="$(printf '%s' "$nodejson" | json_get directAddr)"
      [ -n "$direct" ] && break
    fi
    sleep 0.1
  done
  if [ -z "$direct" ]; then
    echo "serve did not expose directAddr on $port" >&2
    return 1
  fi
  SRC_DIRECT="$direct"
  SRC_NODE_ID="$(printf '%s' "$nodejson" | json_get nodeId)"
}

golden_list() {
  echo "== golden 1/3: List =="
  local store="$WORK/list-store" file="$WORK/list-file.txt" snap="$WORK/list-snap.json" log="$WORK/list-serve.log"
  mkdir -p "$store"
  printf 'hello p2pdrive list\n' >"$file"
  local want_sha want_size
  want_sha="$(sha256sum "$file" | awk '{print $1}')"
  want_size="$(wc -c <"$file" | tr -d ' ')"
  if ! "$BIN" ingest "$file" --storage "$store" --collection colA --path docs/a.txt --copy >/dev/null 2>"$WORK/list-ingest.err"; then
    fail "List: ingest failed: $(cat "$WORK/list-ingest.err")"
    return
  fi
  if ! start_source_node "$store" "$log"; then
    fail "List: serve failed: $(tail -c 1200 "$log" 2>/dev/null)"
    stop_source
    return
  fi
  local token invite
  token="$("$BIN" token --storage "$store" --scope colA --signal "" --ttl 1h | sed -n 's/^token: //p')"
  if [ -z "$token" ]; then
    fail "List: token command produced no token"
    stop_source
    return
  fi
  invite="$(make_invite "$SRC_NODE_ID" "$token" "$SRC_DIRECT")"
  if ! "$BIN" ls "$invite" --json >"$snap" 2>"$WORK/list-ls.err"; then
    fail "List: ls failed: $(cat "$WORK/list-ls.err")"
    stop_source
    return
  fi
  if node -e 'const fs=require("fs");const j=JSON.parse(fs.readFileSync(process.argv[1],"utf8"));const c=(j.snapshot?.collections||[]).find(c=>c.name==="colA");const e=(c?.entries||[]).find(e=>e.path==="docs/a.txt");if(!e||String(e.sha)!==process.argv[2]||Number(e.size)!==Number(process.argv[3])){console.error("snapshot entry mismatch",e);process.exit(1)}' "$snap" "$want_sha" "$want_size"; then
    pass "List: colA/docs/a.txt sha=$want_sha size=$want_size"
  else
    fail "List: snapshot assertion failed; got: $(cat "$snap")"
  fi
  stop_source
}

golden_pull() {
  echo "== golden 2/3: Pull（chunk.v1 分块 + 位图续传 + sha 校验）=="
  local store="$WORK/pull-store" out="$WORK/pull-out" out2="$WORK/pull-out2" big="$WORK/pull-big.bin" log="$WORK/pull-serve.log"
  mkdir -p "$store" "$out"
  head -c 2621440 /dev/urandom >"$big" # 2.5 MiB => 3 个 1 MiB 分块
  local want_sha
  want_sha="$(sha256sum "$big" | awk '{print $1}')"
  if ! "$BIN" ingest "$big" --storage "$store" --collection colB --path movies/big.bin --copy >/dev/null 2>"$WORK/pull-ingest.err"; then
    fail "Pull: ingest failed: $(cat "$WORK/pull-ingest.err")"
    return
  fi
  if ! start_source_node "$store" "$log"; then
    fail "Pull: serve failed: $(tail -c 1200 "$log" 2>/dev/null)"
    stop_source
    return
  fi
  local token invite
  token="$("$BIN" token --storage "$store" --scope colB --signal "" --ttl 1h | sed -n 's/^token: //p')"
  invite="$(make_invite "$SRC_NODE_ID" "$token" "$SRC_DIRECT")"

  if "$BIN" pull "$invite" colB/movies/big.bin --out "$out" >"$WORK/pull.out" 2>"$WORK/pull.err"; then
    local got="$out/colB/movies/big.bin"
    if [ ! -f "$got" ]; then
      fail "Pull: destination file missing: $got"
    elif ! cmp -s "$big" "$got"; then
      fail "Pull: destination bytes differ from source"
    elif ! grep -q 'sha=ok' "$WORK/pull.out"; then
      fail "Pull: output missing sha=ok: $(cat "$WORK/pull.out")"
    elif [ "$(sha256sum "$got" | awk '{print $1}')" != "$want_sha" ]; then
      fail "Pull: sha256 mismatch"
    else
      pass "Pull: colB/movies/big.bin ($(wc -c <"$got" | tr -d ' ') bytes) sha matches"
    fi
  else
    fail "Pull: pull failed: $(cat "$WORK/pull.err")"
  fi

  # 续传路径：预置合法 .part + .part.state（chunk 0 已完成位图），验证 ChunkFetcher 接受并完成。
  local dst2="$out2/colB/movies/big.bin"
  node - "$big" "$dst2" <<'NODE'
const fs = require('fs')
const crypto = require('crypto')
const path = require('path')
const [src, dst] = process.argv.slice(2)
const data = fs.readFileSync(src)
const chunkSize = 1 << 20
const count = Math.ceil(data.length / chunkSize)
fs.mkdirSync(path.dirname(dst), { recursive: true })
const part = Buffer.alloc(data.length)
data.copy(part, 0, 0, Math.min(chunkSize, data.length))
const bits = Buffer.alloc((count + 7) >> 3)
bits[0] |= 1
fs.writeFileSync(dst + '.part', part)
fs.writeFileSync(dst + '.part.state', JSON.stringify({
  fileSha: crypto.createHash('sha256').update(data).digest('hex'),
  size: data.length,
  chunkSize,
  chunkCount: count,
  bitmap: bits.toString('base64'),
}))
NODE
  if "$BIN" pull "$invite" colB/movies/big.bin --out "$out2" >"$WORK/pull2.out" 2>"$WORK/pull2.err"; then
    if [ -f "$dst2" ] && cmp -s "$big" "$dst2" && [ ! -e "$dst2.part.state" ]; then
      pass "Pull: resumed from .part.state bitmap and verified sha"
    else
      fail "Pull: resume output invalid (bytes/state)"
    fi
  else
    fail "Pull: resumed pull failed: $(cat "$WORK/pull2.err")"
  fi
  stop_source
}

golden_browsersave() {
  echo "== golden 3/3: BrowserSave（真实节点 + headless Chrome + web/sdk）=="
  local out
  if out="$(node "$SCRIPT_DIR/e2e-browser.mjs" "$BIN" "$WORK/browser" 2>&1)"; then
    echo "$out"
    pass "BrowserSave: real node + Chrome SDK save bytes/sha verified"
  else
    echo "$out" >&2
    fail "BrowserSave: $(printf '%s' "$out" | tail -n 3 | tr '\n' ' ')"
  fi
}

case "$MODE" in
  all)
    golden_list
    golden_pull
    golden_browsersave
    ;;
  list)
    golden_list
    ;;
  pull)
    golden_pull
    ;;
  browsersave)
    golden_browsersave
    ;;
  *)
    echo "usage: bash scripts/e2e.sh [all|list|pull|browsersave]" >&2
    exit 2
    ;;
esac

finish