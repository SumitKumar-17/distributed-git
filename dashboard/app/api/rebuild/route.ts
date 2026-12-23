import { fetchNode, offline } from "@/lib/coordinator";
import type { NextRequest } from "next/server";

export const dynamic = "force-dynamic";

// POST /api/rebuild  body: {"node":"n1","repo":"org/repo"}
// Calls POST {node}/admin/rebuild/{repo} (docs/admin-api.md) on the node's admin address.
export async function POST(req: NextRequest) {
  let body: { node?: string; repo?: string } = {};
  try {
    body = await req.json();
  } catch {}
  const { node, repo } = body;
  if (!node || !repo || !/^[A-Za-z0-9._-]+$/.test(node) || !/^[A-Za-z0-9._\/-]+$/.test(repo) || repo.includes("..")) {
    return Response.json({ error: "node and repo are required" }, { status: 400 });
  }
  try {
    let r = await fetchNode(node, `/admin/rebuild/${repo}`, { method: "POST" }, 120000);
    if (r && r.res.status === 404) r = await fetchNode(node, `/admin/rebuild/${encodeURIComponent(repo)}`, { method: "POST" }, 120000);
    if (!r) return Response.json({ error: `node ${node} admin API is not reachable from this server. Set HALYARD_NODE_ADDRS, for example ${node}=http://localhost:18081` }, { status: 502 });
    return new Response(await r.res.text(), { status: r.res.status, headers: { "content-type": r.res.headers.get("content-type") ?? "application/json" } });
  } catch (e) {
    return offline(e);
  }
}
