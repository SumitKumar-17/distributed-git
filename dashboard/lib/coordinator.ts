import "server-only";

export function coordinatorBase(): string {
  return (process.env.HALYARD_COORDINATOR || "http://localhost:7000").replace(/\/+$/, "");
}

/** Optional bearer token for admin endpoints (HALYARD_ADMIN_TOKEN). Never sent to the browser. */
export function authHeaders(extra?: HeadersInit): Headers {
  const h = new Headers(extra);
  const t = process.env.HALYARD_ADMIN_TOKEN;
  if (t && !h.has("authorization")) h.set("authorization", `Bearer ${t}`);
  return h;
}

export async function coordFetch(path: string, init: RequestInit = {}, timeoutMs = 3000): Promise<Response> {
  return fetch(coordinatorBase() + path, {
    ...init,
    headers: authHeaders(init.headers),
    cache: "no-store",
    signal: AbortSignal.timeout(timeoutMs),
  });
}

/** Readable reason for a failed fetch. Node reports connection failures as an AggregateError with an empty message. */
export function describeError(err: unknown): string {
  if (!(err instanceof Error)) return String(err);
  if (err.name === "TimeoutError" || err.name === "AbortError") return "timed out";
  const c = err.cause as (Error & { code?: string; errors?: unknown[] }) | undefined;
  const code = c?.code ?? (c?.errors?.[0] as { code?: string } | undefined)?.code;
  if (code === "ECONNREFUSED") return "connection refused";
  if (code) return code;
  return (c?.message || err.message || err.name).trim() || "unreachable";
}

export function offline(err: unknown, status = 502): Response {
  const msg = describeError(err);
  return Response.json({ offline: true, error: msg, coordinator: coordinatorBase() }, { status });
}

/** Relay an upstream response as JSON, or as text when it is not JSON. */
export async function relay(res: Response): Promise<Response> {
  const text = await res.text();
  return new Response(text, {
    status: res.status,
    headers: { "content-type": res.headers.get("content-type") ?? "application/json", "cache-control": "no-store" },
  });
}

interface RegNode {
  name: string;
  http_addr?: string;
  healthy?: boolean;
}

export async function registeredNodes(): Promise<RegNode[]> {
  const res = await coordFetch("/api/nodes");
  if (!res.ok) return [];
  return (await res.json()) as RegNode[];
}

/**
 * Addresses to try for a node, best first.
 * 1. HALYARD_NODE_ADDRS="n1=http://localhost:18081,n2=..." (explicit host mapping)
 * 2. The demo stack publishes node admin ports on the host as n1 -> 18081, n2 -> 18082, ... (docker-compose.yml)
 * 3. The address the node registered, which is only reachable from inside the compose network
 */
export function nodeCandidates(name: string, registered?: string): string[] {
  const out: string[] = [];
  for (const part of (process.env.HALYARD_NODE_ADDRS ?? "").split(",")) {
    const [k, v] = part.split("=");
    if (k?.trim() === name && v) out.push(v.trim().replace(/\/+$/, ""));
  }
  const m = name.match(/^n(\d+)$/);
  if (m) out.push(`http://localhost:${18080 + Number(m[1])}`);
  if (registered) out.push(registered.replace(/\/+$/, ""));
  return Array.from(new Set(out));
}

/** Try each candidate address of a node until one answers. Returns the response and the address used. */
export async function fetchNode(name: string, path: string, init: RequestInit = {}, timeoutMs = 3000): Promise<{ res: Response; addr: string } | null> {
  const reg = (await registeredNodes()).find((n) => n.name === name);
  for (const addr of nodeCandidates(name, reg?.http_addr)) {
    try {
      const res = await fetch(addr + path, { ...init, headers: authHeaders(init.headers), cache: "no-store", signal: AbortSignal.timeout(timeoutMs) });
      return { res, addr };
    } catch {
      // try the next candidate
    }
  }
  return null;
}
