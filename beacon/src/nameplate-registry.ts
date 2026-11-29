import { DurableObject } from "cloudflare:workers";
import { chooseNameplate, secureRandomInt } from "./nameplates";

/**
 * 全局一个：Join Code 编号 → portalId 的映射。
 * 分配时回收该 Portal 之前的编号；解析一次即删除映射；Portal 关闭时回收。
 */
export class NameplateRegistry extends DurableObject<Env> {
  private readonly sql: SqlStorage;

  constructor(ctx: DurableObjectState, env: Env) {
    super(ctx, env);
    this.sql = ctx.storage.sql;
    this.sql.exec(
      "CREATE TABLE IF NOT EXISTS nameplates (nameplate TEXT PRIMARY KEY, portal_id TEXT NOT NULL UNIQUE)",
    );
  }

  /** 为 Portal 分配新编号，同时回收其旧编号。编号用尽时返回 null。 */
  allocate(portalId: string): string | null {
    this.sql.exec("DELETE FROM nameplates WHERE portal_id = ?", portalId);
    const occupied = new Set(
      this.sql
        .exec<{ nameplate: string }>("SELECT nameplate FROM nameplates")
        .toArray()
        .map((r) => r.nameplate),
    );
    const nameplate = chooseNameplate(occupied, secureRandomInt);
    if (nameplate === null) return null;
    this.sql.exec(
      "INSERT INTO nameplates (nameplate, portal_id) VALUES (?, ?)",
      nameplate,
      portalId,
    );
    return nameplate;
  }

  /** 一次性解析：返回 portalId 并删除映射；不存在时返回 null。 */
  resolve(nameplate: string): string | null {
    const rows = this.sql
      .exec<{ portal_id: string }>(
        "DELETE FROM nameplates WHERE nameplate = ? RETURNING portal_id",
        nameplate,
      )
      .toArray();
    return rows[0]?.portal_id ?? null;
  }

  /** 回收 Portal 持有的编号。 */
  release(portalId: string): void {
    this.sql.exec("DELETE FROM nameplates WHERE portal_id = ?", portalId);
  }
}

export function nameplateRegistry(
  env: Env,
): DurableObjectStub<NameplateRegistry> {
  return env.NAMEPLATES.getByName("global");
}
