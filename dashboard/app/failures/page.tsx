import type { Metadata } from "next";
import { FailureSim } from "@/components/FailureSim";

export const metadata: Metadata = { title: "Failure simulator" };

export default function Page() {
  return (
    <div className="wrap app-page">
      <h1>Failure simulator</h1>
      <p className="lede">Break the local demo stack on purpose and watch it recover from the object store. Every response below comes from the running system.</p>
      <FailureSim />
    </div>
  );
}
