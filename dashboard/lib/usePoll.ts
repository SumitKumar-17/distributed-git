"use client";

import { useCallback, useEffect, useRef, useState } from "react";

export type PollStatus = "loading" | "online" | "offline" | "denied" | "error";

export interface Poll<T> {
  data: T | null;
  status: PollStatus;
  error?: string;
  /** HTTP status of the last failed response, when there was one. */
  code?: number;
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
  const [code, setCode] = useState<number>();
  const tick = useRef(0);
  const seq = useRef(0);
  const misses = useRef(0);
  const have = useRef(false);

  const run = useCallback(async () => {
    if (!url) return;
    // Responses can arrive out of order (a poll tick racing a refresh after a fault action); only the newest counts.
    const mine = ++seq.current;
    try {
      const res = await fetch(url, { cache: "no-store" });
      const text = await res.text();
      let body: unknown = null;
      try { body = JSON.parse(text); } catch {}
      if (mine !== seq.current) return;
      if (res.status === 401 || res.status === 403) {
        setData(null);
        have.current = false;
        setStatus("denied");
        setCode(res.status);
        setError(body && typeof body === "object" && "error" in body ? String((body as { error: unknown }).error) : text.trim().slice(0, 200) || `HTTP ${res.status}`);
        return;
      }
      if (body && typeof body === "object" && "offline" in body && (body as { offline: unknown }).offline) {
        // One missed poll keeps the last data on screen; two in a row means the backend is really gone.
        if (++misses.current < 2 && have.current) return;
        const b = body as { error?: unknown; coordinator?: unknown; gateway?: unknown };
        setData(null);
        have.current = false;
        setCode(undefined);
        setStatus("offline");
        setError(String(b.error ?? "unreachable"));
        setTarget(String(b.coordinator ?? b.gateway ?? ""));
        return;
      }
      misses.current = 0;
      if (!res.ok) {
        setStatus("error");
        setCode(res.status);
        setError(body && typeof body === "object" && "error" in body ? String((body as { error: unknown }).error) : text.trim().slice(0, 200) || `HTTP ${res.status}`);
        return;
      }
      if (body === null) {
        setStatus("error");
        setCode(res.status);
        setError("the response was not JSON");
        return;
      }
      setCode(undefined);
      setData(body as T);
      have.current = true;
      setStatus("online");
      setError(undefined);
      setUpdatedAt(Date.now());
    } catch (e) {
      if (mine !== seq.current) return;
      if (++misses.current < 2 && have.current) return;
      setData(null);
        have.current = false;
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

  return { data, status, error, code, target, updatedAt, refresh: run };
}
