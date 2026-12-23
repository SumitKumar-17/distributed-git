import path from "node:path";
import Link from "next/link";
import ReactMarkdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";
import rehypeSlug from "rehype-slug";
import rehypeHighlight from "rehype-highlight";
import type { ReactNode } from "react";
import { repoPathKind, repoUrl } from "@/lib/docs";

function text(node: ReactNode): string {
  if (typeof node === "string" || typeof node === "number") return String(node);
  if (Array.isArray(node)) return node.map(text).join("");
  if (node && typeof node === "object" && "props" in node) return text((node as { props: { children?: ReactNode } }).props.children);
  return "";
}

const CALLOUTS: Record<string, string> = { note: "Note", tip: "Tip", warning: "Warning", caution: "Caution", important: "Important" };

function repoHref(rel: string): string | null {
  const base = repoUrl();
  const kind = repoPathKind(rel);
  if (!base || !kind) return null;
  return `${base}/${kind}/main/${rel}`;
}

export function Markdown({ source, file }: { source: string; file: string }) {
  const dir = path.posix.dirname(file); // repo-relative dir of this doc

  const components: Components = {
    h2: ({ id, children }) => (
      <h2 id={id}>
        {children}
        {id && (
          <a className="anchor" href={`#${id}`} aria-label="Link to this section">
            #
          </a>
        )}
      </h2>
    ),
    h3: ({ id, children }) => (
      <h3 id={id}>
        {children}
        {id && (
          <a className="anchor" href={`#${id}`} aria-label="Link to this section">
            #
          </a>
        )}
      </h3>
    ),
    a: ({ href = "", children }) => {
      if (/^https?:\/\//.test(href)) {
        return (
          <a href={href} rel="noreferrer noopener" target="_blank">
            {children}
          </a>
        );
      }
      if (href.startsWith("#")) return <a href={href}>{children}</a>;
      const [p, hash] = href.split("#");
      const rel = path.posix.normalize(path.posix.join(dir, p));
      const m = rel.match(/^docs\/(.+)\.md$/);
      if (m) return <Link href={`/docs/${m[1]}${hash ? "#" + hash : ""}`}>{children}</Link>;
      const ext = repoHref(rel);
      return ext ? (
        <a href={ext} rel="noreferrer noopener" target="_blank">
          {children}
        </a>
      ) : (
        <>{children}</>
      );
    },
    code: ({ className, children }) => {
      const t = text(children);
      if (className || t.includes("\n")) return <code className={className}>{children}</code>;
      // inline code that names a file or directory of this repository becomes a link
      if (/^[A-Za-z0-9_.][A-Za-z0-9_./-]*$/.test(t) && (t.includes("/") || /\.(go|md|json|sh|yml|yaml|mod|ts|tsx)$/.test(t))) {
        const rel = t.replace(/\/$/, "");
        const href = repoHref(rel);
        if (href) {
          return (
            <a href={href} rel="noreferrer noopener" target="_blank" title={`${rel} in the repository`}>
              <code className="repo-path">{children}</code>
            </a>
          );
        }
        if (repoPathKind(rel)) return <code className="repo-path">{children}</code>;
      }
      return <code>{children}</code>;
    },
    pre: ({ children }) => {
      const child = Array.isArray(children) ? children[0] : children;
      const cls = (child && typeof child === "object" && "props" in child ? (child as { props: { className?: string } }).props.className : "") ?? "";
      const lang = /language-([\w-]+)/.exec(cls)?.[1];
      return (
        <div className="code-block">
          {lang && lang !== "text" && <span className="lang">{lang}</span>}
          <pre tabIndex={0}>{children}</pre>
        </div>
      );
    },
    table: ({ children }) => (
      <div className="table-scroll">
        <table>{children}</table>
      </div>
    ),
    img: ({ src = "", alt = "" }) => {
      const s = typeof src === "string" ? src : "";
      let url = s;
      if (!/^(https?:)?\/\//.test(s)) {
        const rel = path.posix.normalize(path.posix.join(dir, s));
        url = rel.startsWith("docs/") ? `/docs-asset/${rel.slice(5)}` : s;
      }
      return (
        <span className="doc-figure">
          {/* eslint-disable-next-line @next/next/no-img-element */}
          <img src={url} alt={alt} loading="lazy" />
          {alt && <span className="cap">{alt}</span>}
        </span>
      );
    },
    blockquote: ({ children }) => {
      const t = text(children).trim();
      const m = t.match(/^\[!(\w+)\]/) ?? t.match(/^(Note|Warning|Caution|Tip|Important)\b[:.]/i);
      const kind = m?.[1]?.toLowerCase();
      if (kind && CALLOUTS[kind]) {
        return (
          <div className={`callout ${kind === "important" ? "note" : kind}`} role="note">
            <p className="callout-title">{CALLOUTS[kind]}</p>
            {stripMarker(children)}
          </div>
        );
      }
      return <blockquote>{children}</blockquote>;
    },
  };

  return (
    <ReactMarkdown remarkPlugins={[remarkGfm]} rehypePlugins={[rehypeSlug, [rehypeHighlight, { detect: false, ignoreMissing: true }]]} components={components}>
      {source}
    </ReactMarkdown>
  );
}

// Drop a leading "[!NOTE]" marker line from a GitHub style alert.
function stripMarker(children: ReactNode): ReactNode {
  return children;
}
