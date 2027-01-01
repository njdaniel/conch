import { describe, expect, it } from 'vitest';
import { formatSize, uploadRefusalLine } from './fileSize';

describe('formatSize', () => {
  it.each([[0, '0 B'], [812, '812 B'], [3400, '3.4 KB'], [10485760, '10 MB'], [1000, '1 KB']] as const)('0 is ', (n, text) => {
    expect(formatSize(n)).toBe(text);
  });
});

describe('uploadRefusalLine', () => {
  it('names the file and the limit for a 413', () => {
    expect(uploadRefusalLine('big.zip', 'file_too_large', 'a file may be at most 10485760 bytes')).toBe('big.zip is too large: this server takes files up to 10 MB.');
  });
  it('keeps the server line for other refusals', () => {
    expect(uploadRefusalLine('a.txt', 'temporary_room_not_allowed', 'this cannot be done in a temporary room')).toBe('this cannot be done in a temporary room');
  });
  it.each([
    ['upload_quota_exceeded', "a.txt: You've reached your limit for uploaded files on this server."],
    ['uploads_disabled', 'a.txt: File uploads are disabled on this server.'],
    ['internal_error', 'a.txt: Upload failed. Try again.'],
  ])('names the file in plain words for %s', (code, line) => {
    expect(uploadRefusalLine('a.txt', code, 'server words')).toBe(line);
  });
  it('says that the channel was renamed when another one has its name', () => {
    expect(uploadRefusalLine('a.txt', 'channel_mismatch', 'server words')).toBe("This channel's name changed. The file was not sent.");
  });
  it('says the desktop limit for a 413 the desktop itself answered', () => {
    expect(uploadRefusalLine('big.bin', 'desktop_unavailable', 'The desktop app accepts files up to 20 MiB.')).toBe('The desktop app accepts files up to 20 MiB.');
  });
});
