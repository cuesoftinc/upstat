import type { Metadata } from "next";
import { pageTitle } from "@/config/page-title";

export async function generateMetadata({
  params,
}: {
  params: Promise<{ service: string }>;
}): Promise<Metadata> {
  const { service } = await params;
  return { title: pageTitle(`${decodeURIComponent(service)} service`) };
}

export default function Layout({ children }: { children: React.ReactNode }) {
  return children;
}
