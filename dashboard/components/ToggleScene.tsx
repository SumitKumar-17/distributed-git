"use client";

import { useState } from "react";
import type { Scene } from "@/lib/scenes";
import { DiagramPlayer } from "./DiagramPlayer";

/** A diagram with one checkbox that swaps between two scenarios of the same figure. */
export function ToggleScene({ off, on, label, defaultOn = false }: { off: Scene; on: Scene; label: string; defaultOn?: boolean }) {
  const [v, setV] = useState(defaultOn);
  return (
    <div>
      <label className="ui" style={{ display: "inline-flex", gap: "0.5rem", alignItems: "center", fontSize: "0.85rem", margin: "0 0 0.6rem", cursor: "pointer" }}>
        <input type="checkbox" checked={v} onChange={(e) => setV(e.target.checked)} style={{ width: "1rem", height: "1rem", accentColor: "var(--accent)" }} />
        {label}
      </label>
      <DiagramPlayer scene={v ? on : off} />
    </div>
  );
}
