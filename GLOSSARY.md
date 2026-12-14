# Portal

Portal 让一台机器通过一行命令对外开放，供另一端在浏览器中远程控制桌面、使用终端和传输文件。

## Language

**Host**:
运行 Portal 命令、被远程控制的那台机器及其上的 Portal 进程。
_Avoid_: Server, Agent, Device, 被控端服务

**Controller**:
在浏览器中连接 Host 并对其进行操作的一方。
_Avoid_: Client, Viewer

**Portal**:
Host 一次启动所开放的可访问会话，以一条链接标识，随 Host 进程结束而关闭。
_Avoid_: Session, Room, Server

**Beacon**:
运行在 Cloudflare 上、帮助 Host 与 Controller 相互发现并建立连接的后端服务，可由官方托管或自行部署。
_Avoid_: Relay, Server, Backend, 信令服务器

## 访问控制

**Approval**:
在开启了逐个批准的 Portal 中，Host 对某个 Controller 来访做出的批准，批准时确定其 Access Level。默认的 Portal 不需要 Approval。
_Avoid_: 授权, Accept, Pairing

**Access Level**:
Controller 进入 Portal 后拥有的等级：View（仅观看）或 Full（完全控制）。
_Avoid_: Role, Permission

**Rotation**:
Host 作废当前的链接和 Join Code、换发新的；已在 Portal 中的 Controller 不受影响。
_Avoid_: Reset, Refresh, 重置

**Driver**:
当前持有键鼠输入权的那一个 Controller，同一时刻至多一个，只能是 Full 等级。
_Avoid_: Owner, Operator, 主控

**Join Code**:
Host 终端上显示的一次性短数字码，Controller 在 Beacon 首页输入它即可进入，作用等同于 Portal 链接；尝试一次即作废。
_Avoid_: Connection Code, Portal Code, 识别码, 口令

**Verification Code**:
Approval 时在 Host 终端与 Controller 网页上同时显示的短码，用于双方核对这次来访。
_Avoid_: PIN, 口令, Pairing Code

## 能力

**Capability**:
Portal 对外开放的一类能力：Desktop、Shell 或 Files，可在启动时整体禁用。
_Avoid_: Feature, Module

**System Audio**:
Host 上所有应用混合后的声音，属于 Desktop，转发给正在观看 Desktop 的 Controller；Host 可以单独禁用它。
_Avoid_: Sound, 声音, Audio Capability

**Shell Session**:
Host 上的一个终端会话，归 Portal 所有，Controller 断开后继续存在，Full 等级的 Controller 均可接入。
_Avoid_: Terminal, Tab, PTY

## 连接

**TURN**:
Host 与 Controller 无法直连时转发其加密流量的中继，只看到密文。
_Avoid_: Relay
