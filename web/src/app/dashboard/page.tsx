import type { Metadata } from "next";
import DashboardHomePage from "./home-view";

export const metadata: Metadata = { title: "Overview" };

export default function Page() {
  return <DashboardHomePage />;
}
