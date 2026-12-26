import Share from 'react-native-share';
import { shareContent } from '../share';

// react-native-share is mocked centrally in jest.setup.js; these tests
// assert on the payload shareContent builds for the native share sheet.
const mockedOpen = Share.open as jest.Mock;

describe('shareContent', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockedOpen.mockResolvedValue({ success: true });
  });

  it('composes title, description and url into the share message', async () => {
    await shareContent({
      title: 'Solar Farm Token',
      description: 'Fractional solar asset',
      url: 'https://assetforge.example/assets/42',
    });

    expect(mockedOpen).toHaveBeenCalledWith({
      title: 'Solar Farm Token',
      subject: 'Solar Farm Token',
      message:
        'Solar Farm Token\nFractional solar asset\nhttps://assetforge.example/assets/42',
      url: 'https://assetforge.example/assets/42',
    });
  });

  it('omits a missing description instead of leaving a blank line', async () => {
    await shareContent({ title: 'Asset', url: 'https://assetforge.example/a/1' });

    expect(mockedOpen.mock.calls[0][0].message).toBe(
      'Asset\nhttps://assetforge.example/a/1',
    );
  });

  it('shares the image url when one is provided', async () => {
    await shareContent({
      title: 'Asset',
      url: 'https://assetforge.example/a/1',
      imageUrl: 'https://assetforge.example/a/1.png',
    });

    expect(mockedOpen.mock.calls[0][0].url).toBe(
      'https://assetforge.example/a/1.png',
    );
  });
});
