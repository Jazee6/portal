// 接入 Shell Session 时 Host 先回放回滚缓冲。其中的查询序列（设备属性、光标位置……）以前已经应答过，
// xterm 重新解析时会再答一次，转发出去就成了前台程序的垃圾输入，所以回放期间丢掉这些自动应答。

const PREFIX = "replay:";

// xterm 的自动应答：DA（c）、DSR / CPR（n、R）、DECRQM（$y）、窗口报告（t）、kitty 键盘（u）、焦点（I、O），
// 以及 DCS（P）与 OSC（]）应答。用户的按键不会以这些形式出现（带修饰键的 F3 与 CPR 同形，回放期间忽略）。
const AUTO_REPLY =
  // oxlint-disable-next-line no-control-regex -- 匹配的就是转义序列
  /^\x1b(?:\[(?:[?>=]?[\d;]*(?:\$y|[cnRtu])|[IO]$)|[P\]])/;

// 每次接入新建一个。
export class ShellReplay {
  // 还没收到的重放字节数。
  private left = 0;
  // 重放还没解析完。
  private active = false;

  // 通道上的文本消息：replay:<n> 表示随后 n 个字节是重放。
  text(s: string): void {
    if (!s.startsWith(PREFIX)) return;
    const n = Number(s.slice(PREFIX.length));
    if (!Number.isSafeInteger(n) || n <= 0) return;
    this.left = n;
    this.active = true;
  }

  // 写入终端；write 的回调在这一段解析完时调用（xterm 的 term.write）。
  write(
    b: Uint8Array,
    write: (b: Uint8Array, parsed?: () => void) => void,
  ): void {
    if (!this.left) return write(b);
    const head = b.subarray(0, this.left);
    this.left -= head.length;
    if (this.left) return write(head);
    write(head, () => {
      this.active = false;
    });
    if (head.length < b.length) write(b.subarray(head.length));
  }

  // 终端产生的这段输入是不是重放引起的自动应答（不能发给 Host）。
  drops(data: string): boolean {
    return this.active && AUTO_REPLY.test(data);
  }
}
