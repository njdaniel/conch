import type { Locator, Page } from '@playwright/test';
import { fileAttachmentPayloadSchema, type FileAttachmentV1 } from '../src/schema/file';
import { postMessageResponseV2, type PostMessageRequestV2 } from '../src/schema/generated';
import { attach, makeChannel, memberOf, post, upload } from './api';
import { expect, messages, openChannel, signIn, test } from './fixtures';
import { ok, principalId } from './world';

const buffer = (globalThis as unknown as { Buffer: { from(bytes: Uint8Array): Uint8Array<ArrayBuffer> } }).Buffer;

const orientations = [
  { tag: 1, corners: 'RGBY' }, { tag: 2, corners: 'GRYB' },
  { tag: 3, corners: 'YBGR' }, { tag: 4, corners: 'BYRG' },
  { tag: 5, corners: 'RBGY' }, { tag: 6, corners: 'BRYG' },
  { tag: 7, corners: 'YGBR' }, { tag: 8, corners: 'GYRB' },
];

async function quadrants(page: Page, width = 48, height = 32): Promise<Uint8Array<ArrayBuffer>> {
  return Uint8Array.from(await page.evaluate(async ([width, height]) => {
    const canvas = document.createElement('canvas');
    canvas.width = width;
    canvas.height = height;
    const context = canvas.getContext('2d');
    if (context === null) throw new Error('Canvas unavailable');
    ['#f00000', '#00e000', '#0000f0', '#f0e000'].forEach((color, i) => {
      context.fillStyle = color;
      context.fillRect(i % 2 * width / 2, Math.floor(i / 2) * height / 2, width / 2, height / 2);
    });
    const jpeg = await new Promise<Blob | null>((resolve) => { canvas.toBlob(resolve, 'image/jpeg', 1); });
    if (jpeg === null) throw new Error('JPEG encoding unavailable');
    return [...new Uint8Array(await jpeg.arrayBuffer())];
  }, [width, height] as const));
}

function photo(jpeg: Uint8Array, tag: number, longNotes = false) {
  const exif = Uint8Array.of(
    0xff, 0xe1, 0, 34, 0x45, 0x78, 0x69, 0x66, 0, 0,
    0x4d, 0x4d, 0, 42, 0, 0, 0, 8, 0, 1,
    1, 0x12, 0, 3, 0, 0, 0, 1, 0, tag, 0, 0, 0, 0, 0, 0,
  );
  const note = new Uint8Array(longNotes ? 36 * 1024 : 0);
  if (longNotes) {
    note.set([0xff, 0xfe]); // JPEG comment marker
    new DataView(note.buffer).setUint16(2, note.length - 2);
  }
  const bytes = new Uint8Array(jpeg.length + exif.length + 2 * note.length);
  bytes.set(jpeg.subarray(0, 2));
  bytes.set(exif, 2);
  bytes.set(note, 2 + exif.length);
  bytes.set(note, 2 + exif.length + note.length);
  bytes.set(jpeg.subarray(2), 2 + exif.length + 2 * note.length);
  return { filename: longNotes ? 'long-notes.jpg' : `orientation-${String(tag)}.jpg`, mediaType: 'image/jpeg', bytes };
}

async function checkPicture(img: Locator, tag: number, corners: string, scale = 1) {
  await expect(img).toHaveJSProperty('naturalWidth', (tag < 5 ? 48 : 32) * scale);
  await expect(img).toHaveJSProperty('naturalHeight', (tag < 5 ? 32 : 48) * scale);
  const shown = await img.evaluate(async (node: HTMLImageElement) => {
    await node.decode();
    const canvas = document.createElement('canvas');
    const { naturalWidth: width, naturalHeight: height } = node;
    canvas.width = width;
    canvas.height = height;
    const context = canvas.getContext('2d');
    if (context === null) throw new Error('Canvas unavailable');
    context.drawImage(node, 0, 0);
    const corners = [[4, 4], [width - 5, 4], [4, height - 5], [width - 5, height - 5]] as const;
    return corners.map(([x, y]) => {
      const rgb = context.getImageData(x, y, 1, 1).data;
      const red = (rgb[0] ?? 0) > 128;
      const green = (rgb[1] ?? 0) > 128;
      if (red) return green ? 'Y' : 'R';
      if (green) return 'G';
      return (rgb[2] ?? 0) > 128 ? 'B' : '?';
    }).join('');
  });
  expect(shown).toBe(corners);
  const box = await img.boundingBox();
  expect(box === null ? 0 : box.width / box.height).toBeCloseTo(tag < 5 ? 1.5 : 2 / 3);
}

async function checkAttachment(page: Page, scope: Locator, filename: string, tag: number, corners: string) {
  const button = scope.getByRole('button', { name: `Enlarge ${filename}`, exact: true });
  await expect(button).toBeVisible({ timeout: 5000 });
  await checkPicture(button.locator('img'), tag, corners);
  await button.click();
  const viewer = page.getByRole('dialog', { name: filename });
  await checkPicture(viewer.getByRole('img', { name: filename }), tag, corners);
  await viewer.getByRole('button', { name: 'Close', exact: true }).click();
}

test('all eight JPEG orientations open in a channel and in a thread', { tag: '@cross' }, async ({ meet, world }) => {
  const channel = 'jpeg-orientation';
  const token = world.tokens.browser;
  await makeChannel(world, channel);
  await memberOf(world, channel, await principalId(world, token), true);
  const { page } = await meet();
  await signIn(page, world, token, 'browser-test');
  const jpeg = await quadrants(page);
  const files = orientations.map(({ tag }) => photo(jpeg, tag));
  const root = await attach(world, token, channel, 'Channel pictures', files);
  const ids = await Promise.all(files.map((file) => upload(world, token, channel, file.filename, file.mediaType, file.bytes)));
  const data: FileAttachmentV1 = { file_ids: ids.map((file) => file.id) };
  const reply: PostMessageRequestV2 = {
    body: 'Thread pictures', thread_root_id: root.id,
    payload: { schema: fileAttachmentPayloadSchema, data },
  };
  await ok(world, token, 'POST', `/v2/channels/${channel}/messages`, postMessageResponseV2, reply);

  await openChannel(page, channel);
  const channelRow = messages(page).locator(`[data-message-id="${String(root.id)}"]`);
  for (const { tag, corners } of orientations) {
    await checkAttachment(page, channelRow, `orientation-${String(tag)}.jpg`, tag, corners);
  }
  await channelRow.getByRole('button', { name: '1 reply', exact: true }).click();
  const thread = page.getByRole('region', { name: /^Thread around / });
  const threadRow = thread.getByRole('listitem').filter({ hasText: 'Thread pictures' });
  for (const { tag, corners } of orientations) {
    await checkAttachment(page, threadRow, `orientation-${String(tag)}.jpg`, tag, corners);
  }
});

test('a JPEG with more than 64 KiB before the frame opens inline', { tag: '@cross' }, async ({ meet, world }) => {
  const channel = 'jpeg-long-notes';
  const token = world.tokens.browser;
  await makeChannel(world, channel);
  await memberOf(world, channel, await principalId(world, token), true);
  const { page } = await meet();
  await signIn(page, world, token, 'browser-test');
  const file = photo(await quadrants(page), 1, true);
  await attach(world, token, channel, 'Long JPEG notes', [file]);
  await openChannel(page, channel);
  await checkAttachment(page, messages(page), file.filename, 1, 'RGBY');
});

test('the thumbnail and viewer reserve the displayed shape before the picture loads', { tag: '@cross' }, async ({ meet, world }) => {
  const channel = 'jpeg-reserved-space';
  const token = world.tokens.browser;
  await makeChannel(world, channel);
  await memberOf(world, channel, await principalId(world, token), true);
  const { page } = await meet();
  await signIn(page, world, token, 'browser-test');
  // Lying in the file, upright on the screen, and larger than both places.
  const file = photo(await quadrants(page, 1440, 960), 6);
  const message = await attach(world, token, channel, 'Slow JPEG', [file]);
  const after = await post(world, token, channel, 'Text after JPEG');
  const path = '/app/held-photo-3940.jpg';
  let release: () => void = () => undefined;
  const held = new Promise<void>((resolve) => { release = resolve; });
  await page.route(`**${path}`, async (route) => {
    await held;
    await route.fulfill({ body: buffer.from(file.bytes), contentType: file.mediaType });
  });
  await page.evaluate((path) => {
    const create = URL.createObjectURL.bind(URL);
    URL.createObjectURL = (value) => value instanceof Blob && value.type === 'application/octet-stream' ? path : create(value);
  }, path);

  try {
    await openChannel(page, channel);
    const row = messages(page).locator(`[data-message-id="${String(message.id)}"]`);
    const button = row.getByRole('button', { name: `Enlarge ${file.filename}`, exact: true });
    const image = button.locator('img');
    await expect(image).toHaveAttribute('src', path);
    await expect(image).toHaveJSProperty('naturalWidth', 0);
    const box = await image.boundingBox();
    expect(box?.height).toBeCloseTo(256, 0);
    expect(box?.width).toBeCloseTo(256 * 2 / 3, 0);
    expect((await button.boundingBox())?.width).toBeLessThan((box?.width ?? 0) + 4);
    await button.click();
    const viewer = page.getByRole('dialog', { name: file.filename });
    const larger = viewer.getByRole('img', { name: file.filename });
    await expect(larger).toHaveJSProperty('naturalWidth', 0);
    const largerBox = await larger.boundingBox();
    expect(largerBox?.height).toBeGreaterThan(300);
    expect((largerBox?.width ?? 0) / (largerBox?.height ?? 1)).toBeCloseTo(2 / 3);

    const nextRow = messages(page).locator(`[data-message-id="${String(after.id)}"]`);
    const before = await nextRow.boundingBox();
    release();
    await checkPicture(larger, 6, 'BRYG', 30);
    expect(await larger.boundingBox()).toEqual(largerBox);
    await viewer.getByRole('button', { name: 'Close', exact: true }).click();
    await checkPicture(image, 6, 'BRYG', 30);
    expect(await image.boundingBox()).toEqual(box);
    expect((await nextRow.boundingBox())?.y).toBeCloseTo(before?.y ?? -1);
  } finally {
    release();
  }
});
