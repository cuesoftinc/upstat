"use client";

export default function StatusPageError({ reset }: { reset: () => void }) {
  return (
    <main
      id="main"
      tabIndex={-1}
      role="alert"
      className="font-ui flex min-h-screen flex-col items-center justify-center gap-4 bg-bg px-6 text-text"
    >
      <h1 className="text-[24px] font-semibold">
        Status temporarily unavailable
      </h1>
      <p className="max-w-[420px] text-center text-[13px] leading-[1.45] text-text-2">
        We couldn&apos;t load this status page right now. Please try again in a
        moment.
      </p>
      <button
        type="button"
        onClick={reset}
        className="rounded-(--radius) bg-brand px-4 py-2 text-[13px] font-medium text-on-brand transition-colors duration-[var(--duration-fast)] hover:bg-brand-deep"
      >
        Try again
      </button>
    </main>
  );
}
