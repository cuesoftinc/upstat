/**
 * Routes that exist only for tests and QA: the in-app mock API and the /dev
 * component gallery. Outside TEST_MODE, src/proxy.ts answers them with 404
 * (#340).
 */
export const TEST_ONLY_PREFIXES = ["/api/mock", "/dev"] as const;

export function isTestOnlyPath(pathname: string): boolean {
  return TEST_ONLY_PREFIXES.some(
    (prefix) => pathname === prefix || pathname.startsWith(`${prefix}/`),
  );
}
