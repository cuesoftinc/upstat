import type { Metadata } from "next";

export async function generateMetadata({
  params,
}: {
  params: Promise<{ service: string }>;
}): Promise<Metadata> {
  const { service } = await params;
  let name = service;
  try {
    name = decodeURIComponent(service);
  } catch {
    // a stray "%" is not valid percent-encoding; keep the raw segment
  }
  return { title: `${name} service` };
}

export default function Layout({ children }: { children: React.ReactNode }) {
  return children;
}
