import type { Metadata } from "next";

export const metadata: Metadata = { title: "Monitor details" };

export default function Layout({ children }: { children: React.ReactNode }) {
  return children;
}
