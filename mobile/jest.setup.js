/**
 * Shared Jest setup: mocks for native modules used by the mobile app.
 *
 * Loaded via `setupFiles` in jest.config.js before every test file.
 * A test file can still override any of these with its own jest.mock(...)
 * when it needs a more specific double (the existing hook/service tests
 * do exactly that for NetInfo and the API client).
 */

// Official in-memory mock shipped by AsyncStorage.
jest.mock('@react-native-async-storage/async-storage', () =>
  require('@react-native-async-storage/async-storage/jest/async-storage-mock'),
);

// Official NetInfo mock: reports a connected state by default.
jest.mock('@react-native-community/netinfo', () =>
  require('@react-native-community/netinfo/jest/netinfo-mock'),
);

// Safe-area insets without a native view hierarchy.
jest.mock('react-native-safe-area-context', () =>
  require('react-native-safe-area-context/jest/mock'),
);

// Native share sheet: tests assert on the payload instead of opening UI.
jest.mock('react-native-share', () => ({
  __esModule: true,
  default: { open: jest.fn(() => Promise.resolve({ success: true })) },
}));

// Haptics are fire-and-forget native calls.
jest.mock('react-native-haptic-feedback', () => ({
  __esModule: true,
  default: { trigger: jest.fn() },
}));

// Remaining native modules imported by screens/components. They have no
// JS behaviour worth asserting in unit tests, so they are inert doubles
// that keep imports from crashing on missing native bindings.
jest.mock('react-native-splash-screen', () => ({
  __esModule: true,
  default: { hide: jest.fn(), show: jest.fn() },
}));

jest.mock('react-native-biometrics', () => ({
  __esModule: true,
  default: class MockReactNativeBiometrics {
    isSensorAvailable = jest.fn(() =>
      Promise.resolve({ available: false, biometryType: undefined }),
    );
    simplePrompt = jest.fn(() => Promise.resolve({ success: true }));
  },
}));

jest.mock('react-native-push-notification', () => ({
  __esModule: true,
  default: {
    configure: jest.fn(),
    localNotification: jest.fn(),
    cancelAllLocalNotifications: jest.fn(),
  },
}));

jest.mock('react-native-vector-icons/MaterialIcons', () => {
  const React = require('react');
  const { Text } = require('react-native');
  const MockIcon = (props) => React.createElement(Text, props, props.name);
  return { __esModule: true, default: MockIcon };
});

// Ionicons (used by App.tsx) as an inert string component, as on main.
jest.mock('react-native-vector-icons/Ionicons', () => 'Icon');
