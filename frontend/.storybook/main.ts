import { createStorybookConfig } from '../storybook-config.ts'

// Stories call the same in-memory gateway as `npm run dev:mock`, so a component
// that fetches renders with seeded data instead of a spinner.
export default createStorybookConfig()
