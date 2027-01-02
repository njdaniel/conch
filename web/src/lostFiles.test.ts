import { describe, expect, it } from 'vitest';
import { canRead, lostFilesLine, tabLostLine } from './lostFiles';

describe('the words for files the server no longer has (issue #3943)', () => {
  it.each([
    [['a.txt'], 'retry', 'a.txt is no longer on the server. Retry uploads it again.'],
    [['a.txt'], 'none', 'a.txt is no longer on the server.'],
    [['a.txt'], 'choose', 'a.txt is no longer on the server. Choose it again.'],
    [['a.txt', 'b.txt'], 'retry', 'a.txt and b.txt are no longer on the server. Retry uploads them again.'],
    [['a.txt', 'b.txt', 'c.txt'], 'choose', 'a.txt, b.txt and c.txt are no longer on the server. Choose them again.'],
    [[undefined], 'choose', 'A file of this message is no longer on the server. Choose it again.'],
    [['a.txt', undefined], 'choose', 'Some files of this message are no longer on the server. Choose them again.'],
  ] as const)('%j, next %s', (names, next, line) => {
    expect(lostFilesLine(names, next)).toBe(line);
  });

  it.each([
    [['a.txt'], true, 'This tab no longer has a.txt, and the server no longer has its upload. If the message is not in the conversation, choose the file again in a new message.'],
    [['A file.txt'], false, 'This tab no longer has A file.txt, and the server no longer has its upload.'],
    [[undefined], false, 'This tab no longer has a file of this message, and the server no longer has its upload.'],
    [['a.txt', undefined], true, 'This tab no longer has some files of this message, and the server no longer has their uploads. If the message is not in the conversation, choose the files again in a new message.'],
  ] as const)('%j, in a tab without the files, can write: %s', (names, canWrite, line) => {
    expect(tabLostLine(names, canWrite)).toBe(line);
  });

  it.each([
    ['is as it was', () => Promise.resolve(new ArrayBuffer(1)), true],
    ['was changed', () => Promise.reject(new DOMException('changed', 'NotReadableError')), false],
    ['was deleted', () => Promise.resolve(new ArrayBuffer(0)), false],
  ])('knows whether a file can be read when it %s on the disk', async (_how, arrayBuffer, readable) => {
    const file = new Blob(['x']);
    file.slice = () => ({ size: 1, arrayBuffer }) as unknown as Blob;
    expect(await canRead(file)).toBe(readable);
  });
});
