// portal 命令：在本机开放一个 Portal。
package main

import (
	"flag"
	"fmt"
	"os"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// version 由发布构建通过 -ldflags "-X main.version=..." 注入。
var version = "dev"

// protocol 是 Host 实现的协议版本。
var protocol = &portalv1.ProtocolVersion{Major: 1, Minor: 0}

func main() {
	showVersion := flag.Bool("version", false, "打印版本并退出")
	beacon := flag.String("beacon", envOr("PORTAL_BEACON", "https://portal.vuiki.com"), "Beacon 地址")
	flag.Parse()

	if *showVersion {
		fmt.Printf("portal %s (protocol %d.%d)\n", version, protocol.GetMajor(), protocol.GetMinor())
		return
	}

	fmt.Fprintf(os.Stderr, "portal %s：尚未实现（Beacon：%s）\n", version, *beacon)
	os.Exit(1)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
