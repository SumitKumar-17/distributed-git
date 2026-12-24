import type { Poll } from "@/lib/usePoll";
import { BackendOffline } from "./BackendOffline";

/**
 * Shared rendering for the non-data states of a polled backend call. Returns null when the poll holds data,
 * so a page can write `const gate = <BackendState poll={ov} />; if (gate) return gate;`.
 */
export function backendGate(p: Poll<unknown>, what = "coordinator") {
  if (p.status === "loading") return <div className="empty" role="status">Connecting to the {what}...</div>;
  if (p.status === "offline") return <BackendOffline what={what} target={p.target} error={p.error} />;
  if (p.status === "denied") {
    return (
      <div className="offline" role="alert">
        <h2>Admin token missing or rejected</h2>
        <div>
          The {what} answered HTTP {p.code} ({p.error}). Its admin endpoints require a bearer token with the admin role. Start this site with the token set:
        </div>
        <pre>{`HALYARD_ADMIN_TOKEN=<an admin token from DGIT_AUTH_TOKENS> npm run start`}</pre>
        <div style={{ marginTop: "0.6rem", color: "var(--ink-2)" }}>
          The site sends it from the server side only. The demo stack uses the example token from <span className="mono">docker-compose.yml</span>; see <a href="/docs/security">security</a>.
        </div>
      </div>
    );
  }
  if (p.status === "error" || !p.data) {
    return (
      <div className="offline" role="alert">
        <h2>The {what} returned an error</h2>
        <div>{p.error ?? "Unexpected response"}{p.code ? ` (HTTP ${p.code})` : ""}. It is reachable but did not return usable data; check its logs.</div>
      </div>
    );
  }
  return null;
}
