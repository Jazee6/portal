# Join Code 用 CPace 做口令认证密钥交换，且一次性

除了链接，Controller 还可以输入一个短数字码 Join Code（如 `42-718305`）来连接。短码熵太低（密码部分约 20 bit），如果直接拿来派生密钥，Beacon 或任何截获信令的人都能离线穷举。所以 Join Code 只作为 CPace（CFRG 草案，ristretto255）的口令：攻击者每猜一次都必须和 Host 实时完成一次协议，拿不到任何可以离线验证的数据。另外，每个 Join Code 无论成败只能尝试一次，连续失败 5 次后暂停。由于默认不需要 Approval（[ADR-0007](./0007-no-approval-by-default-with-rotation.md)），猜中即可进入，所以这几层限制是 Join Code 安全性的全部依据。

## Considered Options

- **直接用码派生密钥**：实现最简单，但可以被离线暴力破解，不可接受。
- **SPAKE2（RFC 9382）**：已有正式 RFC，但需要固定的 M/N 生成元，TS 端同样要自己实现，与 CPace 相比没有优势。
- **加长到 12 位以上、不用 PAKE**：失去“短码、可以口头报”的意义。

## Consequences

- 协议层自己实现（底层曲线库用 `@noble/curves` 和 `gtank/ristretto255`），必须通过草案的测试向量，并做交叉测试（Go ↔ TS）。
- 编号需要全局唯一，所以 Beacon 新增一个全局 Durable Object（NameplateRegistry）；仍然不用 D1 和 KV。
