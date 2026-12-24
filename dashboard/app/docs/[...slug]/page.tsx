import type { Metadata } from "next";
import Link from "next/link";
import { notFound } from "next/navigation";
import { listDocs, readDoc, repoUrl } from "@/lib/docs";
import { Markdown } from "@/components/Markdown";
import { BenchmarkCaveat, Paper, TitleBlock } from "@/components/Paper";

export const dynamic = "force-dynamic";

export async function generateMetadata({ params }: { params: Promise<{ slug: string[] }> }): Promise<Metadata> {
  const d = readDoc((await params).slug);
  return { title: d?.meta.title ?? "Not found" };
}

export default async function Page({ params }: { params: Promise<{ slug: string[] }> }) {
  const slug = (await params).slug;
  const doc = readDoc(slug);
  if (!doc) notFound();
  const all = listDocs();
  const i = all.findIndex((d) => d.slug === doc.meta.slug);
  const prev = all[i - 1];
  const next = all[i + 1];
  const base = repoUrl();
  const minutes = Math.max(1, Math.round(doc.words / 220));
  return (
    <>
      <TitleBlock
        title={doc.meta.title}
        meta={[
          doc.meta.group,
          `${minutes} min read`,
          base ? (
            <a key="src" href={`${base}/blob/main/${doc.meta.file}`} rel="noreferrer noopener" target="_blank">
              {doc.meta.file}
            </a>
          ) : (
            <span key="src" className="mono">
              {doc.meta.file}
            </span>
          ),
        ]}
      />
      <Paper toc={doc.toc}>
        {(doc.meta.slug.startsWith("paper/") || doc.meta.slug === "benchmarks") && <BenchmarkCaveat />}
        <Markdown source={doc.body} file={doc.meta.file} />
        <nav className="pager" aria-label="More documents">
          <div>
            {prev && (
              <Link href={`/docs/${prev.slug}`}>
                <span className="k">Previous</span>
                <br />
                {prev.title}
              </Link>
            )}
          </div>
          <div className="next">
            {next && (
              <Link href={`/docs/${next.slug}`}>
                <span className="k">Next</span>
                <br />
                {next.title}
              </Link>
            )}
          </div>
        </nav>
      </Paper>
    </>
  );
}
