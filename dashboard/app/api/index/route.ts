import { fetchNode, offline, registeredNodes } from "@/lib/coordinator";
import type { NextRequest } from "next/server";

export const dynamic = "force-dynamic";

// GET /api/index?repo=org/repo[&node=name]
// Reads GET {node}/admin/repos/{repo}/index (docs/admin-api.md) from the named node, or from each healthy
// node in turn. The repo name contains a slash, so the raw form is tried first and the percent-encoded form second.
// Nodes answer {"etag", "index": {...}}; a flat index with "etag" is accepted too. The result is always flat.
export async function GET(req: NextRequest) {
  const repo = req.nextUrl.searchParams.get("repo");
  const node = req.nextUrl.searchParams.get("node");
  if (!repo || !/^[A-Za-z0-9._\/-]+$/.test(repo) || repo.includes("..")) {
    return Response.json({ error: "invalid repo" }, { status: 400 });
  }
  try {
    const names = node ? [node] : (await registeredNodes()).filter((n) => n.healthy).map((n) => n.name);
    if (!names.length) return Response.json({ error: "no healthy node available" }, { status: 503 });
    let sawNode = false;
    for (const name of names) {
      for (const path of [`/admin/repos/${repo}/index`, `/admin/repos/${encodeURIComponent(repo)}/index`]) {
        const r = await fetchNode(name, path);
        if (!r) break;
        sawNode = true;
        if (r.res.ok) {
          const body = (await r.res.json()) as Record<string, unknown>;
          const inner = body.index && typeof body.index === "object" ? (body.index as Record<string, unknown>) : body;
          return Response.json({ ...inner, etag: body.etag ?? inner.etag, served_by: name }, { headers: { "cache-control": "no-store" } });
        }
        if (r.res.status !== 404) break;
      }
    }
    if (!sawNode) return Response.json({ error: "no node admin address was reachable from this server. Set HALYARD_NODE_ADDRS, for example n1=http://localhost:18081" }, { status: 502 });
    return Response.json({ error: "repository index not found on the queried node(s)" }, { status: 404 });
  } catch (e) {
    return offline(e);
  }
}
