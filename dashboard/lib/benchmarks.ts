import "server-only";
import fs from "node:fs";
import path from "node:path";

// Tolerant reader for benchmarks/results/*.json (schema_version 1, see benchmarks/README.md and
// benchmarks/cmd/bench/result.go). Unknown fields are ignored, missing fields become undefined,
// and a malformed file is reported as a warning instead of failing the page.

export interface Stat {
  n?: number;
  median?: number;
  min?: number;
  max?: number;
  mean?: number;
  stddev?: number;
  ci95_lo?: number;
  ci95_hi?: number;
}
export type Summary = Record<string, Stat>;

export interface SystemSpec {
  id: string;
  kind?: string;
  description?: string;
  simulated?: boolean;
  sim_latency_ms?: number;
  backend?: string;
}
export interface RunRow {
  workload: string;
  system: string;
  repetitions?: number;
  failures?: number;
  summary: Summary;
  skipped?: string;
}
export interface ScenarioRow {
  label: string;
  system?: string;
  simulated?: boolean;
  summary: Summary;
  note?: string;
  params?: Record<string, unknown>;
}
export interface ScalingPoint {
  replicas: number;
  summary: Summary;
  skipped?: string;
}
export interface ScalingSeries {
  system: SystemSpec;
  points: ScalingPoint[];
}
export interface BenchFile {
  file: string;
  mtime: number;
  schemaVersion?: number;
  name: string;
  startedAt?: string;
  finishedAt?: string;
  meta: Record<string, unknown>;
  config: Record<string, unknown>;
  systems: SystemSpec[];
  workloads: { name: string; description?: string; concurrency?: number; params?: Record<string, unknown> }[];
  runs: RunRow[];
  scenarios: { key: string; title: string; rows: ScenarioRow[]; status?: string; reason?: string }[];
  scaling?: { replicas: number[]; windowSeconds?: number; warmupSeconds?: number; pushClients?: number; clonePerReplica?: number; repo?: string; caveat?: string; series: ScalingSeries[] };
  notes: string[];
  warnings: string[];
}

export function resultsDir(): { dir: string; envOverride: boolean } {
  const env = process.env.HALYARD_RESULTS_DIR;
  return { dir: env ? path.resolve(env) : path.resolve(process.cwd(), "..", "benchmarks", "results"), envOverride: !!env };
}

const isObj = (x: unknown): x is Record<string, unknown> => typeof x === "object" && x !== null && !Array.isArray(x);
const num = (x: unknown): number | undefined => (typeof x === "number" && Number.isFinite(x) ? x : undefined);
const str = (x: unknown): string | undefined => (typeof x === "string" ? x : undefined);
const arr = (x: unknown): unknown[] => (Array.isArray(x) ? x : []);

function stat(x: unknown): Stat | undefined {
  if (!isObj(x)) return undefined;
  return { n: num(x.n), median: num(x.median), min: num(x.min), max: num(x.max), mean: num(x.mean), stddev: num(x.stddev), ci95_lo: num(x.ci95_lo), ci95_hi: num(x.ci95_hi) };
}
function summary(x: unknown): Summary {
  const out: Summary = {};
  if (isObj(x)) for (const [k, v] of Object.entries(x)) {
    const s = stat(v);
    if (s && s.median !== undefined) out[k] = s;
  }
  return out;
}
function system(x: unknown): SystemSpec | null {
  if (!isObj(x) || !str(x.id)) return null;
  return { id: x.id as string, kind: str(x.kind), description: str(x.description), simulated: x.simulated === true, sim_latency_ms: num(x.sim_latency_ms), backend: str(x.backend) };
}
function scenarioRows(x: unknown): ScenarioRow[] {
  return arr(x).flatMap((r) =>
    isObj(r) ? [{ label: str(r.label) ?? "unlabelled", system: str(r.system), simulated: r.simulated === true, summary: summary(r.summary), note: str(r.note), params: isObj(r.params) ? r.params : undefined }] : [],
  );
}

export function parseBench(file: string, raw: string, mtime = 0): BenchFile {
  const warnings: string[] = [];
  let j: unknown;
  try {
    j = JSON.parse(raw);
  } catch (e) {
    return { file, mtime, name: file, meta: {}, config: {}, systems: [], workloads: [], runs: [], scenarios: [], notes: [], warnings: [`Not valid JSON: ${(e as Error).message}`] };
  }
  if (!isObj(j)) return { file, mtime, name: file, meta: {}, config: {}, systems: [], workloads: [], runs: [], scenarios: [], notes: [], warnings: ["Top level is not an object"] };
  const sv = num(j.schema_version);
  if (sv !== 1) warnings.push(sv === undefined ? "No schema_version field; fields are read on a best-effort basis." : `Unknown schema_version ${sv}; fields are read on a best-effort basis.`);
  const config = isObj(j.config) ? j.config : {};
  const systems = arr(config.systems).map(system).filter((s): s is SystemSpec => !!s);
  const runs: RunRow[] = arr(j.runs).flatMap((r) =>
    isObj(r) && str(r.workload) && str(r.system)
      ? [{ workload: r.workload as string, system: r.system as string, repetitions: num(r.repetitions), failures: num(r.failures), summary: summary(r.summary), skipped: str(r.skipped) }]
      : [],
  );
  const sc = isObj(j.scenarios) ? j.scenarios : {};
  const scenarios: BenchFile["scenarios"] = [
    { key: "wal_persistence", title: "WAL persistence" },
    { key: "replication_lag", title: "Replication lag" },
    { key: "recovery", title: "Recovery" },
  ]
    .map((d) => ({ ...d, rows: scenarioRows(sc[d.key]) }))
    .filter((s) => s.rows.length);
  const comp = isObj(sc.compaction) ? sc.compaction : null;
  if (comp) scenarios.push({ key: "compaction", title: "Compaction", rows: scenarioRows(comp.runs), status: str(comp.status), reason: str(comp.reason) });
  let scaling: BenchFile["scaling"];
  if (isObj(j.scaling)) {
    const s = j.scaling;
    scaling = {
      replicas: arr(s.replica_counts).map(num).filter((n): n is number => n !== undefined),
      windowSeconds: num(s.window_seconds),
      warmupSeconds: num(s.window_warmup_seconds),
      pushClients: num(s.push_clients),
      clonePerReplica: num(s.clone_clients_per_replica),
      repo: str(s.repo),
      caveat: str(s.caveat),
      series: arr(s.series).flatMap((x) => {
        if (!isObj(x)) return [];
        const sys = system(x.system);
        if (!sys) return [];
        const points = arr(x.points).flatMap((p) => (isObj(p) && num(p.replicas) !== undefined ? [{ replicas: p.replicas as number, summary: summary(p.summary), skipped: str(p.skipped) }] : []));
        return [{ system: sys, points }];
      }),
    };
  }
  return {
    file,
    mtime,
    schemaVersion: sv,
    name: str(j.name) ?? file.replace(/\.json$/, ""),
    startedAt: str(j.started_at),
    finishedAt: str(j.finished_at),
    meta: isObj(j.meta) ? j.meta : {},
    config,
    systems,
    workloads: arr(j.workloads).flatMap((w) => (isObj(w) && str(w.name) ? [{ name: w.name as string, description: str(w.description), concurrency: num(w.concurrency), params: isObj(w.params) ? w.params : undefined }] : [])),
    runs,
    scenarios,
    scaling,
    notes: arr(j.notes).filter((n): n is string => typeof n === "string"),
    warnings,
  };
}

export function readBenchmarks(): { dir: string; exists: boolean; files: BenchFile[] } {
  const { dir } = resultsDir();
  if (!fs.existsSync(dir)) return { dir, exists: false, files: [] };
  const files = fs
    .readdirSync(dir)
    .filter((f) => f.endsWith(".json") && !f.startsWith("index"))
    .map((f) => {
      const full = path.join(dir, f);
      return parseBench(f, fs.readFileSync(full, "utf8"), fs.statSync(full).mtimeMs);
    })
    .sort((a, b) => b.mtime - a.mtime);
  return { dir, exists: true, files };
}
