/**
 * When to re-resolve a signed URL that is valid for `remainingMs`: one minute
 * before expiry for normal ten-minute URLs, halfway for short ones, never
 * sooner than five seconds (no tight loop on a skewed clock).
 */
export function refreshDelay(remainingMs: number): number {
  if (remainingMs > 120_000) return remainingMs - 60_000
  return Math.max(5_000, remainingMs / 2)
}
