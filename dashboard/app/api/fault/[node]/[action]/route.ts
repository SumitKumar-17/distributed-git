import { coordFetch, offline, relay } from "@/lib/coordinator";
import type { NextRequest } from "next/server";

export const dynamic = "force-dynamic";

const ACTIONS = new Set(["kill", "restart", "wipe", "gossip"]);

// POST /api/fault/{node}/{action}[?drop=0.5&delay_ms=100]
// Forwarded to the coordinator, which proxies to the node's admin fault API.
export async function POST(req: NextRequest, ctx: { params: Promise<{ node: string; action: string }> }) {
  const { node, action } = await ctx.params;
  if (!ACTIONS.has(action) || !/^[A-Za-z0-9._-]+$/.test(node)) {
    return Response.json({ error: "unsupported action or node name" }, { status: 400 });
  }
  const qs = new URLSearchParams();
  for (const k of ["drop", "delay_ms"]) {
    const v = req.nextUrl.searchParams.get(k);
    if (v !== null && /^[0-9.]+$/.test(v)) qs.set(k, v);
  }
  try {
    const q = qs.toString();
    return await relay(await coordFetch(`/api/fault/${node}/${action}${q ? `?${q}` : ""}`, { method: "POST" }));
  } catch (e) {
    return offline(e);
  }
}
