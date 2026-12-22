// Command p2pdrive 是 1214 的唯一二进制入口：解析子命令 → 组装模块 → 运行。
// 子命令已接线到 identity / blob / library / net / rpc / transfer / api；适配器见 adapters.go。
package main

import "os"

func main() {
	os.Exit(run(os.Args[1:]))
}
