import type { Metadata } from "next";
import Link from "next/link";
import { listDocs } from "@/lib/docs";
import { TitleBlock } from "@/components/Paper";

export const metadata: Metadata = { title: "Documentation" };
export const dynamic = "force-dynamic";

const groups = [
  ["Paper", "The working-draft paper and its reference list. Benchmark tables stay marked pending until a clean run lands."],
  ["Design", "The design as built: components, formats and the reasoning behind each choice."],
  ["Verification", "How correctness is checked: randomized fault schedules, a TLA+ model and a deterministic simulator."],
  ["Research", "What the public article states, kept apart from our own decisions."],
  ["Reference", "Contracts and status."],
  ["Blog", "Longer essays on the protocol and how we test it."],
] as const;

export default function Page() {
  const docs = listDocs();
  return (
    <>
      <TitleBlock title="Documentation" dek="Rendered from the markdown files in the repository's docs directory, so what you read here is what is committed." />
      <div className="wrap" style={{ maxWidth: "52rem", margin: "0 auto" }}>
        {docs.length === 0 && <div className="empty" style={{ marginTop: "2rem" }}>No documents found in ../docs. Run the site from the dashboard directory of the repository.</div>}
        {groups.map(([g, d]) => {
          const items = docs.filter((x) => x.group === g);
          if (!items.length) return null;
          return (
            <section key={g} style={{ marginTop: "2.5rem" }} aria-labelledby={`g-${g}`}>
              <h2 id={`g-${g}`} style={{ fontSize: "1.4rem", fontWeight: 500, margin: 0 }}>
                {g}
              </h2>
              <p style={{ color: "var(--ink-3)", margin: "0.2rem 0 0.5rem", fontSize: "0.95rem" }}>{d}</p>
              <ul className="doc-list">
                {items.map((x) => (
                  <li key={x.slug}>
                    <Link className="t" href={`/docs/${x.slug}`}>
                      {x.title}
                    </Link>
                    <p>{x.excerpt}</p>
                  </li>
                ))}
              </ul>
            </section>
          );
        })}
      </div>
    </>
  );
}
