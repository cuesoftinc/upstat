import type { Metadata } from "next";
import { pageTitle } from "@/config/page-title";

export const metadata: Metadata = { title: pageTitle("New RUM app") };

export default function Layout({ children }: { children: React.ReactNode }) {
  return children;
}
