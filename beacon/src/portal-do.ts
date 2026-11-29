import { DurableObject } from "cloudflare:workers";

// 每个 Portal 一个：转发 Envelope、维护已接纳状态、签发 TURN 凭证。在 M1 §3 实现。
export class PortalDO extends DurableObject<Env> {}
