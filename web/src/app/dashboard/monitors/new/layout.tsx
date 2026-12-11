import type { Metadata } from "next";
import { pageTitle } from "@/config/page-title";

export const metadata: Metadata = { title: pageTitle("New monitor") };

export default function Layout({ children }: { children: React.ReactNode }) {
  return children;
}
