// Command p2pdrive 是 1214 的唯一二进制入口：解析子命令 → 组装模块 → 运行。
// 现状（D1）：子命令分发 + 每个子命令的 flag 解析已就位（cli.go / serve.go / remote.go）；
// 具体逻辑等各 lane 合流后接线（见 docs/spec/modules.md §10）。
package main

import "os"

func main() {
	os.Exit(run(os.Args[1:]))
}
