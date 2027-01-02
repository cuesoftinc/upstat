import { NextResponse, type NextRequest } from "next/server";
import { env } from "@/config/env";
import { isTestOnlyPath } from "@/lib/test-only-routes";

/**
 * The one guard for test-only routes: unless NEXT_PUBLIC_TEST_MODE=true,
 * every request under /api/mock and /dev gets a 404 before any route
 * handler or page runs.
 */
export function proxy(request: NextRequest) {
  if (!env.testMode && isTestOnlyPath(request.nextUrl.pathname)) {
    return new NextResponse(null, { status: 404 });
  }
  return NextResponse.next();
}

export const config = {
  matcher: ["/api/mock", "/api/mock/:path*", "/dev", "/dev/:path*"],
};
