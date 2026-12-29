# 贡献指南

## 环境

- Go（版本见 `host/go.mod`）
- [Bun](https://bun.com)（包管理、脚本、格式化）

buf、protoc-gen-es 等由根 `package.json` 锁定版本；protoc-gen-go 和 golangci-lint 以 `go tool` 方式锁定（分别在 `host/go.mod` 和 `host/golangci-lint.mod`）。不需要全局安装它们。

```sh
bun install
```

## 常用命令

| 命令 | 作用 |
|---|---|
| `bun run dev` | 启动 Vite（网页 HMR，Beacon 运行在 workerd 中）和本地 Host |
| `bun run gen` | 由 `proto/` 生成 Go 与 TS 代码 |
| `bun run gen:licenses` | 重新生成 `portal --licenses` 里的第三方许可声明；增减或升级 Go 依赖后执行 |
| `bun run lint` | buf lint、bun lint（规则见 `.oxlintrc.json`）、bun check 类型检查、go vet、golangci-lint |
| `bun run format` | 格式化（bun fmt、buf format、gofmt） |
| `bun run test` | 全部单测 |
| `bun run build` | 构建网页与 Beacon、Host |

## 上线

官方实例（网页与 Beacon）由 Cloudflare Workers Builds 部署 `production` 分支。推送 `main` 后 CI 通过，`.github/workflows/deploy.yml` 才把 `production` 快进到这个提交；不要直接推送 `production`。

## 发布

1. 推送版本 tag：`git tag v0.1.0 && git push origin v0.1.0`。`.github/workflows/release.yml` 在各平台原生 runner 上构建六个目标，生成 `checksums.txt` 并创建 GitHub Release（tag 带 `-` 时标为 prerelease）。
2. Release 完成后，把根目录 `wrangler.jsonc` 的 `vars.HOST_VERSION` 改成新版本号（不带 `v`）并推送 `main`，上线之后 `/run`、`/run.ps1` 才会下载新版本。

## 约定

- 协议只在 `proto/portal/v1` 中定义。改动后执行 `bun run gen`，生成代码（`proto/ts/`、`host/internal/proto/`）一并提交，CI 会检查两者一致。同一 protocol major 内只做向后兼容的字段增加。
- Go 与 TS 两端的线上格式和密钥派生必须一致。
- 命名、提交信息、测试名使用 [GLOSSARY.md](GLOSSARY.md) 中的术语，避免其中列出的同义词。
- 文档（`docs/`、ADR、GLOSSARY、README）只写中文；代码注释也用中文。
- 涉及架构取舍的改动，在 `docs/adr/` 中新增或修订 ADR。
