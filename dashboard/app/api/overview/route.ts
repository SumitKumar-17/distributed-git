import { coordFetch, offline, relay } from "@/lib/coordinator";

export const dynamic = "force-dynamic";

export async function GET() {
  try {
    return await relay(await coordFetch("/api/overview"));
  } catch (e) {
    return offline(e);
  }
}
