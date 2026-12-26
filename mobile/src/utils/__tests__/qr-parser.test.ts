import { parseQRPayload } from '../qr-parser';

// Stellar account ids are 'G' + 55 base32 chars; contract ids use 'C'.
const ACCOUNT = `G${'A'.repeat(55)}`;
const CONTRACT = `C${'B'.repeat(55)}`;

describe('parseQRPayload', () => {
  it('parses asset deep links in both supported forms', () => {
    expect(parseQRPayload('assetforge://asset/42')).toEqual({
      type: 'asset',
      id: '42',
    });
    expect(parseQRPayload('assetforge:asset:solar-farm_1')).toEqual({
      type: 'asset',
      id: 'solar-farm_1',
    });
  });

  it('URL-decodes asset ids and wallet addresses', () => {
    expect(parseQRPayload('assetforge://asset/solar%20farm')).toEqual({
      type: 'asset',
      id: 'solar farm',
    });
    expect(parseQRPayload(`assetforge://wallet/${ACCOUNT}`)).toEqual({
      type: 'wallet',
      address: ACCOUNT,
    });
  });

  it('accepts raw Stellar account and contract addresses', () => {
    expect(parseQRPayload(ACCOUNT)).toEqual({ type: 'wallet', address: ACCOUNT });
    expect(parseQRPayload(CONTRACT)).toEqual({
      type: 'wallet',
      address: CONTRACT,
    });
  });

  it('trims surrounding whitespace and ignores scheme case', () => {
    expect(parseQRPayload('  AssetForge://Asset/7  ')).toEqual({
      type: 'asset',
      id: '7',
    });
  });

  it('classifies anything else as unknown instead of guessing', () => {
    expect(parseQRPayload('https://example.com/asset/42')).toEqual({
      type: 'unknown',
      value: 'https://example.com/asset/42',
    });
    // Query strings are not part of the deep-link format.
    expect(parseQRPayload('assetforge://asset/42?ref=qr').type).toBe('unknown');
    // One character short of a Stellar address.
    expect(parseQRPayload(`G${'A'.repeat(54)}`).type).toBe('unknown');
    expect(parseQRPayload('')).toEqual({ type: 'unknown', value: '' });
  });
});
