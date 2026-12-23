import type { Metadata } from "next";

export const metadata: Metadata = { title: "RUM drilldown" };

export default function Layout({ children }: { children: React.ReactNode }) {
  return children;
}
