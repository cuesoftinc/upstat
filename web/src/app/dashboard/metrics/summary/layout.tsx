import type { Metadata } from "next";

export const metadata: Metadata = { title: "Metrics summary" };

export default function Layout({ children }: { children: React.ReactNode }) {
  return children;
}
