import fs from "node:fs";
import path from "node:path";
import { DOCS_DIR } from "@/lib/docs";

export const dynamic = "force-dynamic";

const TYPES: Record<string, string> = { ".svg": "image/svg+xml", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp" };

// Serves images referenced from docs/*.md. Only image types under docs/ are readable.
export async function GET(_req: Request, ctx: { params: Promise<{ path: string[] }> }) {
  const { path: parts } = await ctx.params;
  const full = path.resolve(DOCS_DIR, ...parts);
  const type = TYPES[path.extname(full).toLowerCase()];
  if (!type || !full.startsWith(DOCS_DIR + path.sep) || !fs.existsSync(full)) return new Response("not found", { status: 404 });
  const headers: Record<string, string> = { "content-type": type, "cache-control": "no-cache" };
  if (type === "image/svg+xml") headers["content-security-policy"] = "script-src 'none'";
  return new Response(fs.readFileSync(full), { headers });
}
