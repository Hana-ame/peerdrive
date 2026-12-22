#!/usr/bin/env bash
# e2e.sh —— 1214 三条黄金链路（List / Pull / BrowserSave）的端到端编排。
# 只在 CI 里跑（用户 2026-12-22 约束：本地不 build）；由 workflow ci 的 `e2e` job 调用。
# 用法：bash scripts/e2e.sh [all|list|pull|browsersave]
# 现状（D1）：cmd 还没接线，三个场景打印 PENDING 并计入 pending；接线后把 PENDING 换成真实断言。
set -uo pipefail
cd "$(dirname "$0")/.."

if [ -z "${CI:-}" ] && [ "${E2E_ALLOW_LOCAL:-0}" != "1" ]; then
  echo "e2e.sh: 本地不 build / 不跑 e2e（CI-only 约束）；请在 GitHub Actions 的 ci › e2e job 里运行。" >&2
  exit 2
fi

MODE="${1:-all}"
WORK="$(mktemp -d)"
BIN="$WORK/p2pdrive"
trap 'rm -rf "$WORK"' EXIT

echo "== build =="
go build -o "$BIN" ./cmd/p2pdrive

PASS=0
PENDING=0
FAIL=0

finish() {
  echo "== e2e summary: pass=$PASS pending=$PENDING fail=$FAIL (mode=$MODE) =="
  if [ "$FAIL" -ne 0 ]; then
    return 1
  fi
  return 0
}

golden_list() {
  echo "== golden 1/3: List =="
  # 接好后要跑的真实链路（modules.md §10 / §11）：
  #   "$BIN" serve --storage "$WORK/a" --api 127.0.0.1:0 ... &
  #   "$BIN" ingest "$WORK/file.bin" --storage "$WORK/a" --collection colA --path a.bin
  #   "$BIN" share set --storage "$WORK/a" colA
  #   INVITE="$("$BIN" token --storage "$WORK/a" --scope colA --ttl 1h ...)"
  #   "$BIN" ls "$INVITE" --json | grep '"snapshot"'
  echo "PENDING: p2pdrive serve/ingest/share/token/ls 还没接线（D1）"
  PENDING=$((PENDING + 1))
}

golden_pull() {
  echo "== golden 2/3: Pull（.part 续传 + sha 校验）=="
  # 接好后要跑的真实链路：
  #   造 256 MiB 文件（E2E_PULL_MB 可调）→ serve/ingest/share/token →
  #   pull 一半杀掉 → 再 pull 续传 → cmp 源文件与落盘文件。
  echo "PENDING: p2pdrive pull 还没接线（D3）"
  PENDING=$((PENDING + 1))
}

golden_browsersave() {
  echo "== golden 3/3: BrowserSave =="
  # 接好后要跑的真实链路：node 跑 web/sdk 的 save 流程（或 headless 浏览器开 web/panel/panel.html + invite）
  #   → 浏览器端增量 sha256 校验通过。
  echo "PENDING: web/panel BrowserSave 还没接线（D4）"
  PENDING=$((PENDING + 1))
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