import type { Locator, Page } from '@playwright/test';
import { createCredentialResponseV1, createPrincipalResponse, type CreateCredentialRequestV1, type CreatePrincipalRequest } from '../src/schema/credential';
import { AVATAR_SIZE } from '../src/schema/principal';
import { expect, signIn, test } from './fixtures';
import { call, ok, type World } from './world';

const buffer = (globalThis as unknown as { Buffer: { from(bytes: Uint8Array): Uint8Array<ArrayBuffer> } }).Buffer;

// The specs share one server, where a picture that stays is loaded by every
// later page that lists its person.
const removePictures: (() => Promise<void>)[] = [];
test.afterEach(async () => {
  for (const remove of removePictures.splice(0)) await remove();
});

async function profile(page: Page, world: World, secrets: string[], name: string) {
  const person: CreatePrincipalRequest = { kind: 'human', name };
  const { principal } = await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, person);
  const credential: CreateCredentialRequestV1 = { label: name };
  const { token } = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(principal.id)}/credentials`, createCredentialResponseV1, credential);
  secrets.push(token);
  const path = `/v1/principals/${String(principal.id)}/avatar`;
  removePictures.push(async () => {
    expect((await call(world, token, 'DELETE', path)).status).toBe(204);
  });
  await signIn(page, world, token, name);
  await page.getByRole('button', { name: /^Settings/ }).click();
  return {
    settings: page.getByRole('dialog', { name: 'Settings' }).getByRole('region', { name: 'Profile picture' }),
    path,
  };
}

async function quadrants(page: Page): Promise<Uint8Array<ArrayBuffer>> {
  return Uint8Array.from(await page.evaluate(async () => {
    const canvas = document.createElement('canvas');
    canvas.width = 96;
    canvas.height = 64;
    const context = canvas.getContext('2d');
    if (context === null) throw new Error('Canvas unavailable');
    ['#f00000', '#00e000', '#0000f0', '#f0e000'].forEach((colour, i) => {
      context.fillStyle = colour;
      context.fillRect(i % 2 * 48, Math.floor(i / 2) * 32, 48, 32);
    });
    const jpeg = await new Promise<Blob | null>((resolve) => { canvas.toBlob(resolve, 'image/jpeg', 1); });
    if (jpeg === null) throw new Error('JPEG encoding unavailable');
    return [...new Uint8Array(await jpeg.arrayBuffer())];
  }));
}

function photo(jpeg: Uint8Array<ArrayBuffer>, orientation: number, longNotes: boolean) {
  // A TIFF orientation tag in APP1, immediately after the JPEG start marker.
  const exif = Uint8Array.of(
    0xff, 0xe1, 0, 34, 0x45, 0x78, 0x69, 0x66, 0, 0,
    0x4d, 0x4d, 0, 42, 0, 0, 0, 8, 0, 1,
    1, 0x12, 0, 3, 0, 0, 0, 1, 0, orientation, 0, 0, 0, 0, 0, 0,
  );
  // A JPEG segment holds less than 64 KiB. Two comments put the frame past it.
  const note = new Uint8Array(longNotes ? 36 * 1024 : 0);
  if (longNotes) {
    note.set([0xff, 0xfe]);
    new DataView(note.buffer).setUint16(2, note.length - 2);
  }
  const bytes = new Uint8Array(jpeg.length + exif.length + 2 * note.length);
  bytes.set(jpeg.subarray(0, 2));
  bytes.set(exif, 2);
  bytes.set(note, 2 + exif.length);
  bytes.set(note, 2 + exif.length + note.length);
  bytes.set(jpeg.subarray(2), 2 + exif.length + 2 * note.length);
  return { name: `orientation-${String(orientation)}.jpg`, mimeType: 'image/jpeg', buffer: buffer.from(bytes) };
}

async function colours(picture: Locator) {
  return picture.evaluate(async (element) => {
    let canvas: HTMLCanvasElement;
    if (element instanceof HTMLImageElement) {
      await element.decode();
      canvas = document.createElement('canvas');
      canvas.width = element.naturalWidth;
      canvas.height = element.naturalHeight;
      canvas.getContext('2d')?.drawImage(element, 0, 0);
    } else if (element instanceof HTMLCanvasElement) {
      canvas = element;
    } else {
      throw new Error('Expected a picture');
    }
    const context = canvas.getContext('2d');
    if (context === null) throw new Error('Canvas unavailable');
    const { width, height } = canvas;
    const corners = [[0.25, 0.25], [0.75, 0.25], [0.25, 0.75], [0.75, 0.75]] as const;
    return corners.map(([x, y]) => {
      const [red = 0, green = 0, blue = 0] = context.getImageData(x * width, y * height, 1, 1).data;
      if (red > 128) return green > 128 ? 'Y' : 'R';
      if (green > 128) return 'G';
      return blue > 128 ? 'B' : '?';
    }).join('');
  });
}

async function checkPhoto(page: Page, settings: Locator, path: string, file: ReturnType<typeof photo>, expected: string) {
  await settings.getByLabel('Choose picture...').setInputFiles(file);
  const preview = settings.getByRole('img', { name: 'Picture crop preview' });
  const refused = settings.getByText('This picture could not be read. Choose a PNG or JPEG.', { exact: true });
  await expect(preview.or(refused)).toBeVisible();
  expect(await refused.isVisible(), 'the picture picker refused the JPEG').toBe(false);
  expect(await colours(preview), 'crop preview').toBe(expected);

  const picture = settings.getByRole('img', { name: 'Current profile picture' }).locator('img');
  const previous = await picture.count() === 0 ? null : await picture.getAttribute('src');
  const download = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname === path && url.searchParams.has('v') && response.request().method() === 'GET';
  });
  await settings.getByRole('button', { name: 'Save picture' }).click();
  await expect(settings.getByRole('status')).toHaveText('Profile picture saved.');
  const stored = await download;
  expect(stored.ok()).toBe(true);
  expect(stored.headers()['content-type']).toBe('image/png');
  await expect(picture).toHaveAttribute('src', /^blob:/);
  if (previous !== null) await expect(picture).not.toHaveAttribute('src', previous);
  await expect(picture).toHaveJSProperty('naturalWidth', AVATAR_SIZE);
  await expect(picture).toHaveJSProperty('naturalHeight', AVATAR_SIZE);
  expect(await colours(picture), 'picture returned by the server').toBe(expected);
}

test('a profile photo with EXIF at the start previews and saves in all eight orientations', { tag: '@cross' }, async ({ meet, world, secrets }) => {
  const { page } = await meet();
  const { settings, path } = await profile(page, world, secrets, 'profile-orientations');
  const jpeg = await quadrants(page);
  const orientations = [
    [6, 'BRYG'], [1, 'RGBY'], [2, 'GRYB'], [3, 'YBGR'],
    [4, 'BYRG'], [5, 'RBGY'], [7, 'YGBR'], [8, 'GYRB'],
  ] as const;
  for (const [orientation, expected] of orientations) {
    await test.step(`EXIF orientation ${String(orientation)}`, async () => {
      await checkPhoto(page, settings, path, photo(jpeg, orientation, false), expected);
    });
  }
});

test('an upright profile photo with more than 64 KiB of notes previews and saves', { tag: '@cross' }, async ({ meet, world, secrets }) => {
  const { page } = await meet();
  const { settings, path } = await profile(page, world, secrets, 'profile-long-notes');
  await checkPhoto(page, settings, path, photo(await quadrants(page), 6, true), 'BRYG');
});
