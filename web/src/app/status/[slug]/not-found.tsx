import Link from "next/link";

export default function StatusPageNotFound() {
  return (
    <main
      id="main"
      tabIndex={-1}
      className="font-ui flex min-h-screen flex-col items-center justify-center gap-4 bg-bg px-6 text-text"
    >
      <p className="font-data text-[13px] text-text-2">404</p>
      <h1 className="text-[24px] font-semibold">Status page not found</h1>
      <p className="max-w-[420px] text-center text-[13px] leading-[1.45] text-text-2">
        No status page exists at this address — the owner may have renamed its
        slug or unpublished it.
      </p>
      <Link
        href="/"
        className="rounded-(--radius) bg-brand px-4 py-2 text-[13px] font-medium text-on-brand transition-colors duration-[var(--duration-fast)] hover:bg-brand-deep"
      >
        Go to upstat.cuesoft.io
      </Link>
    </main>
  );
}
