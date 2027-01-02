import { notFound } from "next/navigation";
import { env } from "@/config/env";
import { ComponentGallery } from "./gallery";

// Dev-only component gallery for the stage QA loops — every §8.2/§8.2b
// component in its variants, dark then light. Served only in TEST_MODE
// (sandbox deployments run TEST_MODE, so the gallery stays visible there);
// src/proxy.ts returns 404 for /dev/* otherwise.
export const metadata = { title: "Component gallery" };

export default function DevComponentsPage() {
  // same rule as src/proxy.ts; NEXT_PUBLIC_TEST_MODE inlines at build time
  if (!env.testMode) {
    notFound();
  }
  return <ComponentGallery />;
}
