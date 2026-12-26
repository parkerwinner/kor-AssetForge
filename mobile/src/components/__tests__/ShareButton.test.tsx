import React from 'react';
import { Alert } from 'react-native';
import { fireEvent, render, waitFor } from '@testing-library/react-native';
import ShareButton from '../ShareButton';
import { shareContent } from '../../utils/share';
import { useHaptics } from '../../hooks/useHaptics';

jest.mock('../../utils/share', () => ({ shareContent: jest.fn() }));
jest.mock('../../hooks/useHaptics', () => ({ useHaptics: jest.fn() }));

const mockedShare = shareContent as jest.Mock;
const mockedUseHaptics = useHaptics as jest.Mock;
const content = {
  title: 'Solar Farm Token',
  description: 'Fractional solar asset',
  url: 'https://assetforge.example/assets/42',
};

describe('ShareButton', () => {
  const trigger = jest.fn();

  beforeEach(() => {
    jest.clearAllMocks();
    mockedUseHaptics.mockReturnValue({ trigger });
    jest.spyOn(Alert, 'alert').mockImplementation(() => undefined);
  });

  afterEach(() => {
    jest.restoreAllMocks();
  });

  it('shares the content and fires selection haptics on press', async () => {
    mockedShare.mockResolvedValue({ success: true });
    const { getByLabelText, getByText } = render(<ShareButton content={content} />);

    fireEvent.press(getByLabelText('Share'));

    expect(trigger).toHaveBeenCalledWith('selection');
    expect(mockedShare).toHaveBeenCalledWith(content);
    await waitFor(() => expect(getByText('Share')).toBeTruthy());
    expect(Alert.alert).not.toHaveBeenCalled();
  });

  it('shows a busy label and disables itself while sharing', async () => {
    let resolveShare: (value: unknown) => void = () => undefined;
    mockedShare.mockReturnValue(
      new Promise((resolve) => {
        resolveShare = resolve;
      }),
    );
    const { getByLabelText, getByText } = render(<ShareButton content={content} />);

    fireEvent.press(getByLabelText('Share'));

    expect(getByText('Sharing...')).toBeTruthy();
    expect(getByLabelText('Share').props.accessibilityState?.disabled).toBe(true);

    resolveShare({ success: true });
    await waitFor(() => expect(getByText('Share')).toBeTruthy());
  });

  it('alerts when sharing fails for a real error', async () => {
    mockedShare.mockRejectedValue(new Error('No share target available'));
    const { getByLabelText } = render(<ShareButton content={content} />);

    fireEvent.press(getByLabelText('Share'));

    await waitFor(() =>
      expect(Alert.alert).toHaveBeenCalledWith(
        'Unable to share',
        'Please try sharing again.',
      ),
    );
  });

  it('stays silent when the user dismisses the share sheet', async () => {
    mockedShare.mockRejectedValue(new Error('User did not share'));
    const { getByLabelText, getByText } = render(<ShareButton content={content} />);

    fireEvent.press(getByLabelText('Share'));

    await waitFor(() => expect(getByText('Share')).toBeTruthy());
    expect(Alert.alert).not.toHaveBeenCalled();
  });
});
