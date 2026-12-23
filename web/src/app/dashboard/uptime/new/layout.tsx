import type { Metadata } from "next";

export const metadata: Metadata = { title: "New uptime check" };

export default function Layout({ children }: { children: React.ReactNode }) {
  return children;
}
