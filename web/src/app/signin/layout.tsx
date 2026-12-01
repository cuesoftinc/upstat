import type { Metadata } from "next";

// Route metadata for the client-composed signin screen. The root layout's
// title template appends " | Upstat", so only the page name goes here.
export const metadata: Metadata = {
  title: "Sign in",
  description: "Sign in to Upstat with Google",
};

export default function SignInLayout({
  children,
}: {
  children: React.ReactNode;
}) {
  return children;
}
