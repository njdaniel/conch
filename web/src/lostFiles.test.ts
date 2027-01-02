import { describe, expect, it } from 'vitest';
import { lostFilesLine } from './lostFiles';

describe('the words for files the server no longer has (issue #3943)', () => {
  it.each([
    [['a.txt'], true, 'a.txt is no longer on the server. Retry uploads it again.'],
    [['a.txt'], false, 'a.txt is no longer on the server. Choose it again.'],
    [['a.txt', 'b.txt'], true, 'a.txt and b.txt are no longer on the server. Retry uploads them again.'],
    [['a.txt', 'b.txt', 'c.txt'], false, 'a.txt, b.txt and c.txt are no longer on the server. Choose them again.'],
    [[undefined], false, 'A file of this message is no longer on the server. Choose it again.'],
    [['a.txt', undefined], false, 'Some files of this message are no longer on the server. Choose them again.'],
  ] as const)('%j, with the files here: %s', (names, retry, line) => {
    expect(lostFilesLine(names, retry)).toBe(line);
  });
});
