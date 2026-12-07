import { sha256 } from 'hash-wasm'
import { describe, expect, it } from 'vitest'
import { hasLeadingZeroBits, solveRegistrationChallenge } from './registrationPow'

describe('registration proof-of-work', () => {
  it('solves exact UTF8 protocol with leading zero bits', async () => {
    const challenge = '00'.repeat(16)
    const nonce = await solveRegistrationChallenge(challenge, 18)
    expect(nonce).toMatch(/^(0|[1-9][0-9]*)$/)
    const digest = await sha256(`${challenge}:${nonce}`)
    expect(hasLeadingZeroBits(digest, 18)).toBe(true)
    expect(hasLeadingZeroBits(digest, 19)).toBe(false)
  })

  it.each([
    { hex: '00', bits: 8, lower: 7, higher: 9 },
    { hex: '01', bits: 7, lower: 6, higher: 8 },
    { hex: '80', bits: 0, lower: 0, higher: 1 },
    { hex: '0001', bits: 15, lower: 14, higher: 16 },
    { hex: '00000001', bits: 31, lower: 30, higher: 32 },
  ])('counts leading zero bits at the byte boundary for $hex', ({ hex, bits, lower, higher }) => {
    expect(hasLeadingZeroBits(hex, bits)).toBe(true)
    expect(hasLeadingZeroBits(hex, lower)).toBe(true)
    expect(hasLeadingZeroBits(hex, higher)).toBe(false)
  })

  it('rejects malformed hashes and bit counts without reading out of bounds', () => {
    expect(hasLeadingZeroBits('0', 1)).toBe(false)
    expect(hasLeadingZeroBits('xy', 1)).toBe(false)
    expect(hasLeadingZeroBits('00', -1)).toBe(false)
    expect(hasLeadingZeroBits('00', 1.5)).toBe(false)
    expect(hasLeadingZeroBits('00', 9)).toBe(false)
  })

  it.each([-1, 1.5, Number.NaN, Number.POSITIVE_INFINITY, 257])(
    'rejects malformed difficulty %s before hashing',
    async (difficulty) => {
      await expect(solveRegistrationChallenge('00'.repeat(16), difficulty)).rejects.toThrow(RangeError)
    },
  )
})
