export default {
  paths: ['.cucumber/features/**/*.feature'],
  import: ['e2e/cucumber/**/*.mjs'],
  format: ['progress'],
  publishQuiet: true,
}
