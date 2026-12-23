import type { Metadata } from "next";
import { Suspense } from "react";
import { WalExplorer } from "@/components/WalExplorer";

export const metadata: Metadata = { title: "WAL explorer" };

export default function Page() {
  return (
    <div className="wrap app-page">
      <h1>WAL explorer</h1>
      <p className="lede">The index of one repository: the pointers that tile its log, the compaction frontier, and how far each replica has applied.</p>
      <Suspense fallback={<div className="empty">Loading...</div>}>
        <WalExplorer />
      </Suspense>
    </div>
  );
}
