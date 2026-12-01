import type { Metadata, Viewport } from "next";
import { Inter, JetBrains_Mono } from "next/font/google";
import {
  ColorVisionProvider,
  colorVisionInitScript,
} from "@/design/ColorVisionProvider";
import { ThemeProvider, themeInitScript } from "@/design/ThemeProvider";
import { navRailInitScript } from "@/components/ui/NavRail";
import SkipLink from "@/components/ui/SkipLink";
import "./globals.css";

// Design-system fonts (design.md §2): Inter for UI, JetBrains Mono for
// query/data/code text. Exposed as CSS vars consumed by the token layer.
const inter = Inter({
  variable: "--font-inter",
  subsets: ["latin"],
});

const jetbrainsMono = JetBrains_Mono({
  variable: "--font-jetbrains-mono",
  subsets: ["latin"],
});

export const metadata: Metadata = {
  // Absolute base for og/twitter images, canonicals and other metadata
  // URLs (SEO plumbing).
  metadataBase: new URL("https://upstat.cuesoft.io"),
  title: {
    default: "Upstat",
    template: "%s | Upstat"
  },
    description: "All your telemetry. One open platform.",
  // Every route's canonical is its own path, resolved against metadataBase.
  alternates: { canonical: "./" },
};

// No maximumScale: pinch-zoom must stay available (2026-07-21 a11y audit
// blocker — axe meta-viewport on every route; siblings' viewport export is
// the usual pattern).
export const viewport: Viewport = {
  width: "device-width",
  initialScale: 1,
};

export default function RootLayout({
  children,
}: {
  children: React.ReactNode;
}) {
  return (
    // suppressHydrationWarning: the pre-paint script may set data-theme
    // before React hydrates the <html> element (apparule ThemeProvider
    // contract — the persisted-light boot flagged a dev hydration warning)
    <html
      lang="en"
      className={`${inter.variable} ${jetbrainsMono.variable}`}
      suppressHydrationWarning
    >
      <body>
        {/* first focusable on every route; targets the
            route's single <main id="main">. */}
        <SkipLink />
        {/* pre-paint: applies the persisted `upstat.theme` override, the
            `upstat.colorvision` mode and the rail expansion width before
            first paint — static literal scripts (theme-parity canon;
            design.md §5 colorblind mode; CLS perf pass 2026-07-21) */}
        <script dangerouslySetInnerHTML={{ __html: themeInitScript }} />
        <script dangerouslySetInnerHTML={{ __html: colorVisionInitScript }} />
        <script dangerouslySetInnerHTML={{ __html: navRailInitScript }} />
        <ThemeProvider>
          <ColorVisionProvider>{children}</ColorVisionProvider>
        </ThemeProvider>
      </body>
    </html>
  );
}
