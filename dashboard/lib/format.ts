export function fmtNum(v: number | undefined, digits = 3): string {
  if (v === undefined || !Number.isFinite(v)) return "n/a";
  const a = Math.abs(v);
  if (a === 0) return "0";
  if (a >= 1000) return Math.round(v).toLocaleString("en-US");
  if (a >= 100) return v.toFixed(0);
  if (a >= 10) return v.toFixed(1);
  if (a >= 1) return v.toFixed(digits - 1);
  return v.toPrecision(digits);
}

export function metricUnit(key: string): string {
  if (/_mb_per_s$/.test(key)) return "MB/s";
  if (/_per_min$/.test(key)) return "/min";
  if (/_per_s$/.test(key)) return "/s";
  if (/_ms$/.test(key) || /_ms_/.test(key)) return "ms";
  if (/_ns$/.test(key)) return "ns";
  if (/_mb$/.test(key) || /_mb_/.test(key)) return "MB";
  if (/_bytes$/.test(key)) return "B";
  if (/_pct$/.test(key)) return "%";
  return "";
}

export function bytes(n: number | undefined): string {
  if (n === undefined) return "n/a";
  const u = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  let v = n;
  while (v >= 1024 && i < u.length - 1) (v /= 1024, i++);
  return `${v < 10 && i > 0 ? v.toFixed(1) : Math.round(v)} ${u[i]}`;
}

export function nsToHuman(ns: number | undefined): string {
  if (ns === undefined) return "n/a";
  if (ns < 1e3) return `${Math.round(ns)} ns`;
  if (ns < 1e6) return `${(ns / 1e3).toFixed(1)} us`;
  if (ns < 1e9) return `${(ns / 1e6).toFixed(1)} ms`;
  return `${(ns / 1e9).toFixed(2)} s`;
}

export function ago(iso?: string): string {
  if (!iso) return "n/a";
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return iso;
  const s = Math.round((Date.now() - t) / 1000);
  if (s < 0) return "just now";
  if (s < 60) return `${s}s ago`;
  if (s < 3600) return `${Math.round(s / 60)}m ago`;
  if (s < 86400) return `${Math.round(s / 3600)}h ago`;
  return `${Math.round(s / 86400)}d ago`;
}

export function fmtInt(v: number | undefined): string {
  return v === undefined || !Number.isFinite(v) ? "n/a" : Math.round(v).toLocaleString("en-US");
}
