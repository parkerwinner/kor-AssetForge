/**
 * Jest configuration for the React Native mobile app.
 *
 * Uses the official `react-native` preset (haste map, RN transformer and
 * native-module mocks shipped with react-native) plus a shared setup file
 * that mocks the native modules this app depends on, so individual test
 * files no longer repeat the same jest.mock boilerplate.
 */
module.exports = {
  preset: 'react-native',
  // Kept from the previous inline `jest` config in package.json.
  testEnvironment: 'node',
  setupFiles: ['<rootDir>/jest.setup.js'],
  moduleFileExtensions: ['ts', 'tsx', 'js', 'jsx', 'json', 'node'],
  // Cold RN/Babel transforms can exceed Jest's 5s default on slow CI.
  testTimeout: 15000,
  testMatch: ['**/__tests__/**/*.test.{ts,tsx}'],
  // The preset only transpiles react-native/@react-native packages; the
  // navigation, Stellar and testing-library packages also ship untranspiled
  // ESM/Flow sources that Jest must transform.
  transformIgnorePatterns: [
    'node_modules/(?!(react-native|@react-native[^/]*|@react-navigation|react-native-.*|@stellar[^/]*|@testing-library)/)',
  ],
  // Coverage is collected from all of src/ (main's scope); screens and
  // navigation wiring still need a navigation/native harness and are
  // covered by manual/E2E testing for now (see docs/MOBILE_TESTING.md).
  collectCoverageFrom: [
    'src/**/*.{ts,tsx}',
    '!src/**/*.d.ts',
    '!src/**/__tests__/**',
  ],
  coverageDirectory: 'coverage',
  coverageReporters: ['text', 'lcov', 'json-summary'],
};
