// Shapes from docs/admin-api.md. Everything optional is read defensively because the
// backend is being implemented independently of this site.

export interface NodeInfo {
  name: string;
  http_addr?: string;
  gossip?: string;
  last_seen?: string;
  healthy?: boolean;
}

export interface NodeStats {
  pushes?: number;
  push_conflicts?: number;
  push_errors?: number;
  fetches?: number;
  syncs?: number;
  sync_fresh?: number;
  rebuilds?: number;
  hints_acted?: number;
  anti_entropy_runs?: number;
  lag_last_ns?: number;
  lag_max_ns?: number;
  lag_avg_ns?: number;
  compactions?: number;
  compaction_errors?: number;
  compact_ns?: number;
}

export interface GossipStats {
  sent?: number;
  received?: number;
  dropped?: number;
  duplicates?: number;
  stale?: number;
  malformed?: number;
  drop_rate?: number;
  delay_ms?: number;
}

export interface NodeStatus {
  name: string;
  reachable?: boolean;
  disabled?: boolean;
  repos?: { repo: string; applied_seq: number; etag?: string }[];
  stats?: NodeStats;
  gossip?: GossipStats;
}

export interface ReplicaProgress {
  node: string;
  applied_seq: number;
  lag_seq: number | null;
  /** false when the node holds no local copy of the repository (coordinator lists every node) */
  held?: boolean;
  reachable?: boolean;
  healthy?: boolean;
}

export interface RepoOverview {
  repo: string;
  last_seq: number;
  frontier_seq?: number;
  entries?: number;
  refs?: number;
  replicas?: ReplicaProgress[];
}

/** A node as the coordinator reports it. Status fields may sit at the top level (docs/admin-api.md) or nested under `status` (what the current coordinator returns); both are accepted. */
export interface RawNode extends Omit<NodeStatus, "gossip"> {
  status?: NodeStatus;
  healthy?: boolean;
  http_addr?: string;
  last_seen?: string;
  gossip?: GossipStats | string;
}

export interface Overview {
  nodes?: RawNode[];
  repos?: RepoOverview[];
  store?: { objects?: number; bytes?: number };
  // Not part of the contract; some backends may report it. Only shown when present.
  compaction?: unknown;
  operations?: unknown;
}

export interface IndexEntry {
  seq: number;
  /** First sequence covered. Absent for a single push. Compaction pointers cover [from, seq]. */
  from?: number;
  id?: string;
  key?: string;
  sha256?: string;
  size?: number;
  node?: string;
  created_at?: string;
  kind?: string;
  pack?: { key?: string; sha256?: string; size?: number };
}

export interface RepoIndex {
  version?: number;
  repo?: string;
  last_seq: number;
  frontier?: number;
  entries?: IndexEntry[];
  refs?: Record<string, string>;
  recent_ids?: string[];
  updated_at?: string;
  updated_by?: string;
  etag?: string;
}

export interface OfflineBody {
  offline: true;
  error: string;
  coordinator: string;
}

export interface FlatNode extends NodeStatus {
  healthy?: boolean;
  http_addr?: string;
  last_seen?: string;
  gossip_addr?: string;
}

export function flattenNode(n: RawNode): FlatNode {
  const st: NodeStatus = n.status ?? { ...n, gossip: typeof n.gossip === "object" ? n.gossip : undefined };
  return {
    name: n.name,
    reachable: n.reachable,
    disabled: st.disabled,
    repos: st.repos,
    stats: st.stats,
    gossip: typeof st.gossip === "object" ? st.gossip : typeof n.gossip === "object" ? n.gossip : undefined,
    gossip_addr: typeof n.gossip === "string" ? n.gossip : undefined,
    healthy: n.healthy,
    http_addr: n.http_addr,
    last_seen: n.last_seen,
  };
}
