import { create, toJson } from "@bufbuild/protobuf";
import { VersionInfoSchema } from "@portal/proto/beacon";
import {
  PROTOCOL_MAJOR,
  PROTOCOL_MIN_MAJOR,
  PROTOCOL_MINOR,
} from "@portal/proto/protocol";
import { Hono } from "hono";

export { NameplateRegistry } from "./nameplate-registry";
export { PortalDO } from "./portal-do";

const app = new Hono<{ Bindings: Env }>();

app.get("/version.json", (c) =>
  c.json(
    toJson(
      VersionInfoSchema,
      create(VersionInfoSchema, {
        webVersion: c.env.WEB_VERSION,
        protocolMin: { major: PROTOCOL_MIN_MAJOR, minor: 0 },
        protocolMax: { major: PROTOCOL_MAJOR, minor: PROTOCOL_MINOR },
      }),
    ),
  ),
);

// 以下路由在 M1 §3 实现。
const notImplemented = () => new Response("Not Implemented", { status: 501 });
app.post("/api/portals", notImplemented);
app.post("/api/join/:nameplate", notImplemented);
app.get("/api/portals/:id/ws", notImplemented);

export default app;
