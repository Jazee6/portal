import { DurableObject } from "cloudflare:workers";

// 全局一个：Join Code 编号的分配、一次性解析与回收。在 M1 §3 实现。
export class NameplateRegistry extends DurableObject<Env> {}
