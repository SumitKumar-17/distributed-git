export function BackendOffline({ what = "coordinator", target, error }: { what?: string; target?: string; error?: string }) {
  return (
    <div className="offline" role="alert">
      <h2>Backend offline</h2>
      <div>
        The {what} at <span className="mono">{target || "http://localhost:7000"}</span> did not answer{error ? <> ({error})</> : null}. No numbers are shown because none can be read. Start the demo stack from the
        repository root:
      </div>
      <pre>{`docker compose up -d --build        # MinIO, coordinator, nodes n1 n2 n3, gateway
# or run the scripted demo and leave it running
scripts/demo.sh --keep`}</pre>
      <div style={{ marginTop: "0.6rem", color: "var(--ink-2)" }}>
        The coordinator address is read from <span className="mono">HALYARD_COORDINATOR</span> (default <span className="mono">http://localhost:7000</span>). This page retries every few seconds.
      </div>
    </div>
  );
}
