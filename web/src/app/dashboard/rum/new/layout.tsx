import type { Metadata } from "next";

export const metadata: Metadata = { title: "New RUM app" };

export default function Layout({ children }: { children: React.ReactNode }) {
  return children;
}
