import type { Metadata } from "next";
import { LiveDashboard } from "@/components/LiveDashboard";

export const metadata: Metadata = { title: "Live dashboard" };

export default function Page() {
  return (
    <div className="wrap app-page">
      <h1>Live dashboard</h1>
      <p className="lede">Read directly from the coordinator, refreshed every two seconds. If the stack is not running this page says so and shows nothing else.</p>
      <LiveDashboard />
    </div>
  );
}
