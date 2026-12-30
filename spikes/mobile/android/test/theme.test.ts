/// <reference types="node" />
// The app's look agrees with the browser app's, in both places it is written
// (#3005): the palette screens use, and the native one shown before them.
import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { palette } from '../src/logic/theme';

const css = readFileSync('../../../web/src/app.css', 'utf8');
const res = 'android/app/src/main/res';
const read = (path: string): string => readFileSync(`${res}/${path}`, 'utf8');
const attribute = (name: string): string | undefined => new RegExp(`<item name="${name}">([^<]+)</item>`).exec(read('values/styles.xml'))?.[1];
const colour = (name: string): string | undefined => new RegExp(`<color name="${name}">([^<]+)</color>`).exec(read('values/colors.xml'))?.[1];

// app.css's first block: :root, the dark palette a browser starts with.
const root = /^:root \{([^}]*)\}/m.exec(css)?.[1] ?? '';

for (const [name, value] of Object.entries(palette)) {
  const token = '--' + name.replace(/[A-Z]/g, (c) => '-' + c.toLowerCase());
  test(`${name} is the browser app's ${token}`, () => {
    assert.equal(new RegExp(`${token}: (#[0-9a-f]{6});`).exec(root)?.[1], value);
  });
}

const native = [
  ['conch_bg', palette.bg],
  ['conch_raised', palette.raised],
  ['conch_text', palette.text],
  ['conch_muted', palette.muted],
  ['conch_accent', palette.accent],
] as const;
for (const [name, value] of native) {
  test(`the native ${name} is the palette's`, () => {
    assert.equal(colour(name), value);
  });
}

function luminance(hex: string): number {
  const [r, g, b] = [1, 3, 5].map((i) => {
    const c = parseInt(hex.slice(i, i + 2), 16) / 255;
    return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  }) as [number, number, number];
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}
function contrast(a: string, b: string): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x) as [number, number];
  return (hi + 0.05) / (lo + 0.05);
}

const pairs: readonly (readonly [keyof typeof palette, keyof typeof palette, number])[] = [
  ['text', 'bg', 4.5],
  ['text', 'raised', 4.5],
  ['muted', 'bg', 4.5],
  ['muted', 'raised', 4.5],
  ['onAccent', 'accent', 4.5],
  ['onAccent', 'danger', 4.5],
  ['danger', 'bg', 4.5],
  ['danger', 'dangerBg', 4.5],
  ['borderStrong', 'bg', 3],
  ['warn', 'surface', 3],
  ['focus', 'bg', 3],
];
for (const [front, back, least] of pairs) {
  test(`${front} on ${back} can be read`, () => {
    assert.ok(contrast(palette[front], palette[back]) >= least);
  });
}

// What Android draws before, around and in place of the app's own screens.
const window_: readonly (readonly [string, string])[] = [
  ['android:windowBackground', '@color/conch_bg'],
  ['android:statusBarColor', '@color/conch_bg'],
  ['android:navigationBarColor', '@color/conch_bg'],
  ['android:windowLightStatusBar', 'false'],
  ['android:windowLightNavigationBar', 'false'],
  ['android:windowSplashScreenBackground', '@color/conch_bg'],
  ['android:windowSplashScreenAnimatedIcon', '@mipmap/ic_launcher_foreground'],
];
for (const [name, value] of window_) {
  test(`the window's ${name} is ${value}`, () => {
    assert.equal(attribute(name), value);
  });
}

test('the window does not follow a light phone', () => {
  assert.match(read('values/styles.xml'), /<style name="AppTheme" parent="Theme\.AppCompat\.NoActionBar">/);
  assert.match(readFileSync('android/app/src/main/java/com/conchspike/MainApplication.kt', 'utf8'), /setDefaultNightMode\(AppCompatDelegate\.MODE_NIGHT_YES\)/);
});

const icons = ['ic_launcher', 'ic_launcher_round'] as const;
for (const icon of icons) {
  test(`${icon} is an adaptive icon with a layer for themed icons`, () => {
    const xml = read(`mipmap-anydpi-v26/${icon}.xml`);
    for (const layer of ['background', 'foreground', 'monochrome']) assert.match(xml, new RegExp(`<${layer} android:drawable="@(color|mipmap)/ic_launcher_\\w+" />`));
  });
}

// PNG: the width is the four bytes at 16. dp at each density.
const densities = [
  ['mdpi', 1],
  ['hdpi', 1.5],
  ['xhdpi', 2],
  ['xxhdpi', 3],
  ['xxxhdpi', 4],
] as const;
for (const [density, scale] of densities) {
  test(`the icons for ${density} are there at their size`, () => {
    for (const [name, dp] of [['ic_launcher_foreground', 108], ['ic_launcher', 48], ['ic_launcher_round', 48]] as const) {
      const file = `${res}/mipmap-${density}/${name}.png`;
      assert.ok(existsSync(file), file);
      assert.equal(readFileSync(file).readUInt32BE(16), dp * scale, file);
    }
  });
}
