// Mirror of worker/karaoke_worker/cover.py rotate_hue: the generated cover's
// gradient runs from the theme background to that colour with its HSL hue
// rotated by 40°, keeping saturation and lightness (Python colorsys formulas).

const ONE_THIRD = 1 / 3
const ONE_SIXTH = 1 / 6
const TWO_THIRD = 2 / 3

function rgbToHls(r: number, g: number, b: number): [number, number, number] {
  const maxc = Math.max(r, g, b)
  const minc = Math.min(r, g, b)
  const l = (minc + maxc) / 2
  if (minc === maxc) return [0, l, 0]
  const s = l <= 0.5 ? (maxc - minc) / (maxc + minc) : (maxc - minc) / (2 - maxc - minc)
  const rc = (maxc - r) / (maxc - minc)
  const gc = (maxc - g) / (maxc - minc)
  const bc = (maxc - b) / (maxc - minc)
  const h = r === maxc ? bc - gc : g === maxc ? 2 + rc - bc : 4 + gc - rc
  return [(((h / 6) % 1) + 1) % 1, l, s]
}

function channel(m1: number, m2: number, hue: number): number {
  const h = ((hue % 1) + 1) % 1
  if (h < ONE_SIXTH) return m1 + (m2 - m1) * h * 6
  if (h < 0.5) return m2
  if (h < TWO_THIRD) return m1 + (m2 - m1) * (TWO_THIRD - h) * 6
  return m1
}

function hlsToRgb(h: number, l: number, s: number): [number, number, number] {
  if (s === 0) return [l, l, l]
  const m2 = l <= 0.5 ? l * (1 + s) : l + s - l * s
  const m1 = 2 * l - m2
  return [channel(m1, m2, h + ONE_THIRD), channel(m1, m2, h), channel(m1, m2, h - ONE_THIRD)]
}

/** #RRGGBB with its hue rotated by `degrees` (lowercase #rrggbb). */
export function rotateHue(hex: string, degrees = 40): string {
  const [r, g, b] = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255)
  const [h, l, s] = rgbToHls(r, g, b)
  const out = hlsToRgb((h + degrees / 360) % 1, l, s)
  return '#' + out.map((c) => Math.round(c * 255).toString(16).padStart(2, '0')).join('')
}
