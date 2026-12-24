import "server-only";
import fs from "node:fs";
import path from "node:path";
import { execFileSync } from "node:child_process";
import GithubSlugger from "github-slugger";
import type { TocItem } from "@/components/Toc";

export const REPO_ROOT = path.resolve(process.cwd(), "..");
export const DOCS_DIR = path.join(REPO_ROOT, "docs");

export interface DocMeta {
  slug: string;
  file: string; // path relative to the repo root
  title: string;
  excerpt: string;
  group: "Paper" | "Design" | "Verification" | "Research" | "Reference" | "Blog";
  order: number;
}

const ORDER = [
  "paper/halyard", "paper/references",
  "architecture", "protocol", "design-decisions", "guarantees", "git-compatibility", "observability", "security",
  "chaos-testing", "formal-verification", "simulation",
  "research-notes", "related-work", "s3-notes",
  "admin-api", "implementation-roadmap", "benchmarks", "HANDOFF",
];
const GROUP: Record<string, DocMeta["group"]> = {
  "paper/halyard": "Paper",
  "paper/references": "Paper",
  architecture: "Design",
  protocol: "Design",
  "design-decisions": "Design",
  guarantees: "Design",
  "git-compatibility": "Design",
  observability: "Design",
  security: "Design",
  "chaos-testing": "Verification",
  "formal-verification": "Verification",
  simulation: "Verification",
  "research-notes": "Research",
  "related-work": "Research",
  "s3-notes": "Research",
  "admin-api": "Reference",
  "implementation-roadmap": "Reference",
  benchmarks: "Reference",
  HANDOFF: "Reference",
};

export function stripInline(md: string): string {
  return md
    .replace(/!\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
    .replace(/[`*_]/g, "")
    .trim();
}

function excerptOf(src: string): string {
  const lines = src.split("\n");
  let inFence = false;
  const para: string[] = [];
  for (const l of lines.slice(1)) {
    if (l.startsWith("```")) inFence = !inFence;
    if (inFence || l.startsWith("#") || l.startsWith("|") || l.startsWith("![")) {
      if (para.length) break;
      continue;
    }
    if (!l.trim()) {
      if (para.length) break;
      continue;
    }
    if (/^\*[^*]+\*$/.test(l.trim())) continue;
    para.push(l.trim());
  }
  const t = stripInline(para.join(" ")).replace(/^Abstract\.\s*/i, "");
  return t.length > 230 ? t.slice(0, 227).replace(/\s+\S*$/, "") + "..." : t;
}

export function listDocs(): DocMeta[] {
  const out: DocMeta[] = [];
  const add = (rel: string, slug: string, group: DocMeta["group"], order: number) => {
    const full = path.join(REPO_ROOT, rel);
    const src = fs.readFileSync(full, "utf8");
    const h1 = src.match(/^#\s+(.+)$/m);
    out.push({ slug, file: rel, title: h1 ? stripInline(h1[1]) : slug, excerpt: excerptOf(src), group, order });
  };
  if (!fs.existsSync(DOCS_DIR)) return out;
  const top = fs.readdirSync(DOCS_DIR).filter((f) => f.endsWith(".md"));
  for (const f of top) {
    const slug = f.replace(/\.md$/, "");
    const idx = ORDER.indexOf(slug);
    add(`docs/${f}`, slug, GROUP[slug] ?? "Reference", idx >= 0 ? idx : 100);
  }
  const paperDir = path.join(DOCS_DIR, "paper");
  if (fs.existsSync(paperDir)) {
    for (const f of fs.readdirSync(paperDir).filter((x) => x.endsWith(".md")).sort()) {
      const slug = `paper/${f.replace(/\.md$/, "")}`;
      const idx = ORDER.indexOf(slug);
      add(`docs/paper/${f}`, slug, "Paper", idx >= 0 ? idx : 50);
    }
  }
  const blogDir = path.join(DOCS_DIR, "blog");
  if (fs.existsSync(blogDir)) {
    for (const f of fs.readdirSync(blogDir).filter((x) => x.endsWith(".md")).sort()) {
      add(`docs/blog/${f}`, `blog/${f.replace(/\.md$/, "")}`, "Blog", 200 + out.length);
    }
  }
  return out.sort((a, b) => a.order - b.order || a.slug.localeCompare(b.slug));
}

export function readDoc(slug: string[]): { meta: DocMeta; body: string; toc: TocItem[]; words: number } | null {
  const key = slug.join("/");
  const meta = listDocs().find((d) => d.slug === key);
  if (!meta) return null;
  const src = fs.readFileSync(path.join(REPO_ROOT, meta.file), "utf8");
  const body = src.replace(/^#\s+.+\n+/, "");
  return { meta, body, toc: extractToc(body), words: body.split(/\s+/).length };
}

export function extractToc(md: string): TocItem[] {
  const slugger = new GithubSlugger();
  const items: TocItem[] = [];
  let fence = false;
  for (const l of md.split("\n")) {
    if (l.startsWith("```")) fence = !fence;
    if (fence) continue;
    const m = l.match(/^(##|###)\s+(.+?)\s*$/);
    if (!m) continue;
    const text = stripInline(m[2]);
    const id = slugger.slug(text);
    items.push({ id, text, level: m[1] === "##" ? 2 : 3 });
  }
  return items;
}

let repoUrlCache: string | null | undefined;
export function repoUrl(): string | null {
  if (repoUrlCache !== undefined) return repoUrlCache;
  let u = process.env.HALYARD_REPO_URL?.replace(/\/+$/, "") ?? null;
  if (!u) {
    try {
      const raw = execFileSync("git", ["-C", REPO_ROOT, "remote", "get-url", "origin"], { encoding: "utf8", stdio: ["ignore", "pipe", "ignore"] }).trim();
      const m = raw.match(/^git@([^:]+):(.+?)(\.git)?$/) ?? raw.match(/^https?:\/\/([^/]+)\/(.+?)(\.git)?$/);
      if (m) u = `https://${m[1]}/${m[2]}`;
    } catch {}
  }
  repoUrlCache = u;
  return u;
}

/** Return "blob" or "tree" if the repo-relative path exists, otherwise null. */
export function repoPathKind(rel: string): "blob" | "tree" | null {
  if (rel.includes("..") || path.isAbsolute(rel)) return null;
  try {
    const st = fs.statSync(path.join(REPO_ROOT, rel));
    return st.isDirectory() ? "tree" : "blob";
  } catch {
    return null;
  }
}
