import '@testing-library/jest-dom/vitest'
import { afterEach, beforeEach } from 'vitest'

// Mock scrollIntoView which is not implemented in jsdom
Element.prototype.scrollIntoView = () => {}

// Fail any test that logs a console error or warning, such as React's "not
// wrapped in act(...)". Some vitest reporters hide the output of passing tests.
let problems: string[] = []
const record = (...args: unknown[]) => {
  problems.push(args.map(String).join(' '))
}
console.error = record
console.warn = record

beforeEach(() => {
  problems = []
})

afterEach(() => {
  if (problems.length > 0) {
    throw new Error(`Unexpected console errors or warnings:\n${problems.join('\n')}`)
  }
})
