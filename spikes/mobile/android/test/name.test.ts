/// <reference types="node" />
// What a person sees the app called (#3596): the release build is "Conch", and
// the debug and spike builds, installed beside it, have names of their own.
import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';

const src = 'android/app/src';
const appName = (set: string): string | undefined => {
  const path = `${src}/${set}/res/values/strings.xml`;
  return existsSync(path) ? /<string name="app_name">([^<]+)<\/string>/.exec(readFileSync(path, 'utf8'))?.[1] : undefined;
};
// A build type's own resource wins over main's.
const nameOf = (type: string): string | undefined => appName(type) ?? appName('main');

const builds: [string, string][] = [
  ['release', 'Conch'],
  ['debug', 'Conch (dev)'],
  ['spike', 'Conch (test)'],
];

for (const [type, want] of builds) {
  test(`the ${type} build is called ${want}`, () => {
    assert.equal(nameOf(type), want);
  });
}

test('the three builds have three different names', () => {
  assert.equal(new Set(builds.map(([type]) => nameOf(type))).size, builds.length);
});

test('the launcher, app info and recent apps all read app_name', () => {
  const manifest = readFileSync(`${src}/main/AndroidManifest.xml`, 'utf8');
  const labels = [...manifest.matchAll(/android:label="([^"]*)"/g)].map((m) => m[1]);
  assert.deepEqual(labels, ['@string/app_name', '@string/app_name']);
});

test('app.json shows Conch and keeps the component name MainActivity asks for', () => {
  const app: unknown = JSON.parse(readFileSync('app.json', 'utf8'));
  assert.deepEqual(app, { name: 'ConchSpike', displayName: 'Conch' });
  assert.match(readFileSync(`${src}/main/java/com/conchspike/MainActivity.kt`, 'utf8'), /getMainComponentName\(\): String = "ConchSpike"/);
});
