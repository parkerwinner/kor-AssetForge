# Mobile Testing

The React Native app in `mobile/` is unit-tested with
[Jest](https://jestjs.io/) (official `react-native` preset) and
[React Native Testing Library](https://callstack.github.io/react-native-testing-library/)
for component and hook tests.

## Running tests

```bash
cd mobile
npm install
npm test              # run the whole suite once
npm test -- --watch   # watch mode while developing
npm run test:coverage # suite + coverage report in mobile/coverage/
```

To run the same suite in CI, add a `mobile-test` job to
`.github/workflows/ci.yml` (mirroring the existing `mobile-lint` job):

```yaml
  mobile-test:
    name: Mobile Unit Tests
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - name: Setup Node
        uses: actions/setup-node@v4
        with:
          node-version: '22'
          cache: 'npm'
          cache-dependency-path: 'mobile/package-lock.json'
      - name: Install mobile deps
        run: |
          cd mobile
          npm install
      - name: Run mobile unit tests with coverage
        run: |
          cd mobile
          npm test -- --ci --coverage
      - name: Upload mobile coverage
        if: always()
        uses: actions/upload-artifact@v4
        with:
          name: mobile-coverage
          path: mobile/coverage
          if-no-files-found: ignore
```

## Layout

- `mobile/jest.config.js` — Jest configuration: RN preset, shared setup
  file, transform rules for untranspiled dependencies, and coverage
  collection from the logic layers (`components`, `hooks`, `services`,
  `store`, `utils`).
- `mobile/jest.setup.js` — shared mocks for native modules (AsyncStorage,
  NetInfo, safe-area-context, share sheet, haptics, splash screen,
  biometrics, push notifications, vector icons). Test files should rely on
  these instead of repeating `jest.mock` boilerplate; a file may still
  override a mock when it needs a more specific double.
- Tests live next to the code they cover, in `__tests__/` folders
  (plus a smoke test in `src/__tests__/`):
  - `src/components/__tests__/` — component tests (RNTL `render`,
    `fireEvent`, accessibility queries).
  - `src/hooks/__tests__/` — hook tests (RNTL `renderHook`).
  - `src/services/__tests__/`, `src/utils/__tests__/` — plain unit tests.

## Writing tests

- Query components the way users and assistive tech see them:
  `getByText`, `getByLabelText`, `getByRole`. Avoid asserting on style
  objects or internal state.
- Mock at the module boundary you own (e.g. `../../utils/share`,
  `../../hooks/useOffline`), not deep inside React Native.
- Native modules are already mocked in `jest.setup.js`; assert on the
  mocked calls (for example the payload passed to `Share.open`) instead
  of re-mocking them per file.
- Cover the failure path, not just the happy path: offline state,
  rejected writes, dismissed share sheets and corrupt cached data all
  have tests today — keep that bar for new code.

## Coverage scope

Coverage is collected from all of `src/`. Screens and navigation wiring
need a navigation/native
harness and are exercised manually and in E2E for now; adding screen
tests with a mocked navigation container is the natural next step.
