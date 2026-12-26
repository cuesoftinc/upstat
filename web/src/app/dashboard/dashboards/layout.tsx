import type { Metadata } from "next";

export const metadata: Metadata = {
  title: { default: "Dashboards", template: "%s | Upstat" },
};

export default function Layout({ children }: { children: React.ReactNode }) {
  return children;
}
