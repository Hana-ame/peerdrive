#!/usr/bin/env bash
# check-deps.sh -- 1214 依赖方向门（只由 GitHub Actions 执行；本地不 build）：
#   * core 只允许 import 标准库；
#   * 其它模块的 import 只许指向更低的层（L3 -> L2 -> L1 -> L0）；
#   * 同一顶层模块内部（含子包）不算违规；
#   * cmd/p2pdrive 是 wiring 入口，豁免；
#   * web/console 是嵌入式静态资源包（只允许标准库），按 L0 处理。
set -euo pipefail
cd "$(dirname "$0")/.."

MOD="github.com/Hana-ame/peerdrive"
declare -A LAYER=(
  [core]=0
  [blob]=1
  [net]=1
  [identity]=1
  [library]=2
  [rpc]=2
  [transfer]=2
  [api]=3
  [web]=0
)
fail=0
checked=0

while IFS='|' read -r pkg imports; do
  if [ -z "${pkg:-}" ]; then
    continue
  fi
  checked=$((checked + 1))
  rel="${pkg#"$MOD"/}"
  if [ "$rel" = "$pkg" ]; then
    echo "✗ package outside module: $pkg"
    fail=1
    continue
  fi
  src="${rel%%/*}"
  if [ "$src" = "cmd" ]; then
    continue
  fi
  src_layer="${LAYER[$src]:-unknown}"
  if [ "$src_layer" = "unknown" ]; then
    echo "✗ unknown top-level module: $pkg"
    fail=1
    continue
  fi
  for imp in $imports; do
    case "$imp" in
      "$MOD"/*)
        trel="${imp#"$MOD"/}"
        tgt="${trel%%/*}"
        if [ "$tgt" = "$src" ]; then
          continue
        fi
        tgt_layer="${LAYER[$tgt]:-unknown}"
        if [ "$tgt_layer" = "unknown" ]; then
          echo "✗ unknown target module: $pkg → $imp"
          fail=1
          continue
        fi
        if [ "$tgt_layer" -ge "$src_layer" ]; then
          echo "✗ layered import violation: $pkg (L$src_layer) → $imp (L$tgt_layer)"
          fail=1
        fi
        ;;
      *)
        if [ "$src" = "core" ]; then
          case "${imp%%/*}" in
            *.*)
              echo "✗ core must stay stdlib-only: $pkg → $imp"
              fail=1
              ;;
          esac
        fi
        ;;
    esac
  done
done < <(go list -f '{{.ImportPath}}|{{join .Imports " "}}' ./...)

if [ "$fail" -ne 0 ]; then
  echo "check-deps: FAILED"
  exit 1
fi
echo "check-deps: OK ($checked packages checked)"