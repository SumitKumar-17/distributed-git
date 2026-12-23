export const dynamic = "force-dynamic";

// GET /gateway/status on the gateway (docs/admin-api.md): recent routing decisions and failovers.
export async function GET() {
  const base = (process.env.HALYARD_GATEWAY || "http://localhost:8000").replace(/\/+$/, "");
  try {
    const res = await fetch(`${base}/gateway/status`, { cache: "no-store", signal: AbortSignal.timeout(2500) });
    return new Response(await res.text(), { status: res.status, headers: { "content-type": "application/json", "cache-control": "no-store" } });
  } catch (e) {
    const msg = e instanceof Error ? (e.cause instanceof Error ? e.cause.message : e.message) : String(e);
    return Response.json({ offline: true, error: msg, gateway: base }, { status: 502 });
  }
}
