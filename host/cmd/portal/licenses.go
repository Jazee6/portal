package main

import _ "embed"

// openh264License 是 --licenses 首先打印的部分。Cisco 的 OpenH264 二进制许可要求在向用户展示许可信息的地方转载它的全文（见 openh264 包）。
//
//go:embed licenses.txt
var openh264License string

// thirdPartyLicenses 是二进制里链接的全部第三方模块的许可声明：MIT、BSD 等许可要求随二进制附上。
// 由 scripts/licenses.ts 生成（bun run gen:licenses），CI 检查是否过期。
//
//go:embed third_party_licenses.txt
var thirdPartyLicenses string
