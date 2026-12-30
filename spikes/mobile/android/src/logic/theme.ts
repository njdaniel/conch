// The app's colours (#3005): the browser app's dark palette, under the names
// web/src/app.css gives them in :root. Conch opens dark there whatever the
// device's setting, and so does this app; it has no theme setting. A unit test
// (test/theme.test.ts) compares these with app.css and with the native copies
// in android/app/src/main/res/values/colors.xml.
export const palette = {
  bg: '#111416',
  surface: '#171b1e',
  raised: '#1f2428',
  border: '#323a40',
  borderStrong: '#6f7b83',
  text: '#e8ece9',
  muted: '#a7b0ab',
  accent: '#6fd69b',
  onAccent: '#0d1912',
  danger: '#ff8a80',
  dangerBg: '#3a1c1c',
  warn: '#e8c06a',
  focus: '#8ec5ff',
} as const;
