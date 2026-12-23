"use client";

import { useCallback, useEffect, useRef, useState } from "react";

export type PollStatus = "loading" | "online" | "offline" | "error";

export interface Poll<T> {
  data: T | null;
  status: PollStatus;
  error?: string;
  target?: string;
  updatedAt: number | null;
  refresh: () => void;
}

/** Polls a same-origin JSON endpoint. Never substitutes data: on failure `data` is kept from the last success only until `status` flips to offline, then cleared. */
export function usePoll<T>(url: string | null, ms: number, enabled = true): Poll<T> {
  const [data, setData] = useState<T | null>(null);
  const [status, setStatus] = useState<PollStatus>("loading");
  const [error, setError] = useState<string>();
  const [target, setTarget] = useState<string>();
  const [updatedAt, setUpdatedAt] = useState<number | null>(null);
  const tick = useRef(0);

  const run = useCallback(async () => {
    if (!url) return;
    try {
      const res = await fetch(url, { cache: "no-store" });
      const body = await res.json().catch(() => null);
      if (body && typeof body === "object" && "offline" in body && body.offline) {
        setData(null);
        setStatus("offline");
        setError(String(body.error ?? "unreachable"));
        setTarget(String(body.coordinator ?? body.gateway ?? ""));
        return;
      }
      if (!res.ok) {
        setStatus("error");
        setError(body && typeof body === "object" && "error" in body ? String(body.error) : `HTTP ${res.status}`);
        return;
      }
      setData(body as T);
      setStatus("online");
      setError(undefined);
      setUpdatedAt(Date.now());
    } catch (e) {
      setData(null);
      setStatus("offline");
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [url]);

  useEffect(() => {
    if (!url || !enabled) return;
    let alive = true;
    const loop = async () => {
      await run();
      if (alive) tick.current = window.setTimeout(loop, ms);
    };
    loop();
    return () => {
      alive = false;
      window.clearTimeout(tick.current);
    };
  }, [url, ms, enabled, run]);

  return { data, status, error, target, updatedAt, refresh: run };
}
