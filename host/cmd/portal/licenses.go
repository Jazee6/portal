package main

import _ "embed"

// licenses 是 --licenses 打印的许可信息。Cisco 的 OpenH264 二进制许可要求在向用户展示许可信息的地方转载它的全文（见 openh264 包）；
// gopus（System Audio 的 Opus 编码）是 BSD-3，二进制分发要附上它的版权声明与许可条款。
//
//go:embed licenses.txt
var licenses string
