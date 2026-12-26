import React from 'react';
import { render } from '@testing-library/react-native';
import OfflineIndicator from '../OfflineIndicator';
import { useOffline } from '../../hooks/useOffline';

jest.mock('../../hooks/useOffline', () => ({ useOffline: jest.fn() }));

const mockedUseOffline = useOffline as jest.Mock;

describe('OfflineIndicator', () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  it('renders an accessible offline banner when offline', () => {
    mockedUseOffline.mockReturnValue({ isOffline: true });

    const { getByText, UNSAFE_getByProps } = render(<OfflineIndicator />);

    expect(
      getByText(
        'You are offline. Showing saved data; changes will sync when you reconnect.',
      ),
    ).toBeTruthy();
    expect(UNSAFE_getByProps({ accessibilityRole: 'alert' })).toBeTruthy();
  });

  it('renders nothing while online', () => {
    mockedUseOffline.mockReturnValue({ isOffline: false });

    const { queryByText, toJSON } = render(<OfflineIndicator />);

    expect(queryByText(/You are offline/)).toBeNull();
    expect(toJSON()).toBeNull();
  });

  it('registers a sync callback with useOffline so rejected writes surface', () => {
    mockedUseOffline.mockReturnValue({ isOffline: false });

    render(<OfflineIndicator />);

    expect(mockedUseOffline).toHaveBeenCalledTimes(1);
    expect(typeof mockedUseOffline.mock.calls[0][0]).toBe('function');
  });
});
