// Language names and choices for translation (design §6.1): the provider's
// list, named in the reader's own UI language by Intl.DisplayNames (no
// dependency, design §9). A code the platform cannot name is shown as itself.
import type { TranslationSettingsV1 } from '../schema/generated';

const namers = new Map<string, Intl.DisplayNames | null>();

function namer(locale: string): Intl.DisplayNames | null {
  if (!namers.has(locale)) {
    let made: Intl.DisplayNames | null = null;
    try {
      made = new Intl.DisplayNames([locale, 'en'], { type: 'language', fallback: 'code' });
    } catch {
      made = null;
    }
    namers.set(locale, made);
  }
  return namers.get(locale) ?? null;
}

export function uiLocale(): string {
  return typeof navigator === 'undefined' ? 'en' : navigator.language || 'en';
}

export function uiLocales(): readonly string[] {
  if (typeof navigator === 'undefined') return ['en'];
  return navigator.languages.length > 0 ? navigator.languages : [navigator.language || 'en'];
}

// languageName is a tag's name in the reader's language: "Spanish" for es.
export function languageName(code: string, locale = uiLocale()): string {
  try {
    const name = namer(locale)?.of(code);
    return name === undefined || name === '' ? code : name;
  } catch {
    return code;
  }
}

// targets is every language the provider translates into, sorted by name.
export function targets(settings: TranslationSettingsV1, locale = uiLocale()): string[] {
  const all = new Set<string>();
  for (const language of settings.languages ?? []) for (const target of language.targets) all.add(target);
  return [...all].sort((a, b) => languageName(a, locale).localeCompare(languageName(b, locale), locale));
}

// sources is every language the provider translates from, sorted by name:
// the choices of Don't translate.
export function sources(settings: TranslationSettingsV1, locale = uiLocale()): string[] {
  const all = new Set<string>();
  for (const language of settings.languages ?? []) all.add(language.code);
  return [...all].sort((a, b) => languageName(a, locale).localeCompare(languageName(b, locale), locale));
}

// defaultTarget is the first of the reader's locales the provider lists, by
// the whole tag and then by its language alone: "es-MX" finds "es".
export function defaultTarget(settings: TranslationSettingsV1, locales: readonly string[]): string | null {
  const listed = new Set(targets(settings));
  // The server answers before it has read the provider's list: until it
  // has, the reader's own language is the target, and the server says if
  // the provider cannot translate into it.
  if (listed.size === 0) return locales.map((locale) => locale.split('-')[0] ?? '').find((base) => base !== '') ?? null;
  for (const locale of locales) {
    if (listed.has(locale)) return locale;
    const base = locale.split('-')[0] ?? '';
    if (listed.has(base)) return base;
  }
  return listed.has('en') ? 'en' : ([...listed][0] ?? null);
}
