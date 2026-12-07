import { sha256 } from 'hash-wasm'

/** Returns whether a hex digest starts with exactly the requested zero-bit prefix. */
export function hasLeadingZeroBits(hex: string, bits: number): boolean {
  if (hex.length % 2 !== 0 || !/^[0-9a-fA-F]*$/.test(hex)) return false
  if (!Number.isInteger(bits) || bits < 0 || bits > hex.length * 4) return false

  const wholeBytes = Math.floor(bits / 8)
  for (let i = 0; i < wholeBytes; i += 1) {
    if (Number.parseInt(hex.slice(i * 2, i * 2 + 2), 16) !== 0) return false
  }
  const remainingBits = bits % 8
  if (remainingBits === 0) return true
  const mask = (0xff << (8 - remainingBits)) & 0xff
  const byte = Number.parseInt(hex.slice(wholeBytes * 2, wholeBytes * 2 + 2), 16)
  return (byte & mask) === 0
}

function cancelled(): DOMException {
  return new DOMException('Registration proof-of-work was cancelled', 'AbortError')
}

/**
 * Solves SHA-256(UTF8(challenge + ":" + nonce)). The optional guard is used by
 * the worker to stop an obsolete request without sharing cancellation state.
 */
export async function solveRegistrationChallenge(
  challenge: string,
  difficulty: number,
  isCancelled: () => boolean = () => false,
): Promise<string> {
  if (!Number.isInteger(difficulty) || difficulty < 0 || difficulty > 256) {
    throw new RangeError('Registration proof-of-work difficulty must be an integer from 0 to 256')
  }

  for (let nonce = 0n; ; nonce += 1n) {
    if (isCancelled()) throw cancelled()
    const candidate = nonce.toString(10)
    const digest = await sha256(`${challenge}:${candidate}`)
    if (
      hasLeadingZeroBits(digest, difficulty) &&
      (difficulty === 256 || !hasLeadingZeroBits(digest, difficulty + 1))
    ) {
      return candidate
    }
    // A macrotask yield lets the worker receive cancel/new-request messages.
    if (nonce % 256n === 0n) await new Promise<void>((resolve) => setTimeout(resolve, 0))
  }
}
