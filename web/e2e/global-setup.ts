import { ensureOriginalFixture, ensureVideoFixture } from './support/media'

export default function globalSetup() {
  ensureVideoFixture()
  ensureOriginalFixture()
}
