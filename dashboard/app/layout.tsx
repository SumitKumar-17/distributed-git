import type { Metadata, Viewport } from "next";
import "@fontsource-variable/newsreader";
import "@fontsource-variable/newsreader/wght-italic.css";
import "@fontsource/ibm-plex-sans/400.css";
import "@fontsource/ibm-plex-sans/500.css";
import "@fontsource/ibm-plex-sans/600.css";
import "@fontsource/ibm-plex-mono/400.css";
import "@fontsource/ibm-plex-mono/500.css";
import "./globals.css";
import { SiteHeader } from "@/components/SiteHeader";

export const metadata: Metadata = {
  title: { default: "Halyard", template: "%s | Halyard" },
  description:
    "Halyard: a research implementation of a write-ahead log on object storage as the basis of a distributed Git engine.",
};

export const viewport: Viewport = {
  themeColor: [
    { media: "(prefers-color-scheme: light)", color: "#fbfbfa" },
    { media: "(prefers-color-scheme: dark)", color: "#101418" },
  ],
};

const themeInit = `try{var t=localStorage.getItem('halyard-theme');if(t==='light'||t==='dark')document.documentElement.dataset.theme=t}catch(e){}`;

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    <html lang="en" suppressHydrationWarning>
      <head>
        <script dangerouslySetInnerHTML={{ __html: themeInit }} />
      </head>
      <body>
        <a className="skip" href="#main">
          Skip to content
        </a>
        <SiteHeader />
        <main id="main">{children}</main>
        <footer className="site-footer">
          <div className="wrap">
            <p>
              Halyard is an independent research implementation. It is inspired by the public article
              &quot;Git at any scale&quot; but is not affiliated with its authors, and every design choice not
              attributed to the article is our own.
            </p>
            <p>Numbers on the dashboard come from a live coordinator or are not shown. Numbers on the benchmark page come from recorded result files.</p>
          </div>
        </footer>
      </body>
    </html>
  );
}
