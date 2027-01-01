// Settings → Language and translation (design §5.2, §6.1; UX-07, UX-08,
// UX-22): where translation runs and what it keeps, and the person's one
// preference, stored on the server so every client follows it. Hidden
// entirely while the server has no provider or its switch is off: no control
// for a feature that does not exist (UX-07).
import { useId, useRef, useState } from 'react';
import { translationSettingsHeading } from './About';
import { useTranslation } from './context';
import { defaultTarget, languageName, sources, targets, uiLocales } from './languages';
import { localityLine } from './Sheets';
import { busyButton } from '../busyButton';

interface Preferences {
  readonly target: string | null;
  readonly auto: boolean;
  readonly never: readonly string[];
}

type SaveNotice = { readonly kind: 'saved'; readonly values: string } | { readonly kind: 'failed'; readonly line: string };

function preferenceKey({ target, auto, never }: Preferences): string {
  return JSON.stringify([target, auto, never]);
}

export function TranslationSettings({ guest = false }: { readonly guest?: boolean }) {
  const { client, snapshot } = useTranslation();
  const id = useId();
  const { settings, prefs } = snapshot;
  const saved = prefs?.target ?? (settings === null ? null : defaultTarget(settings, uiLocales()));
  const unsaved = prefs?.target === undefined;
  const stored: Preferences = {
    target: saved,
    auto: prefs?.auto ?? false,
    never: prefs?.never_translate ?? (unsaved && saved !== null ? [saved] : []),
  };
  // What the server holds replaces the form when it changes, unless the
  // person has edits not yet saved: a background read (a reconnect, the
  // language list arriving) never throws away what they chose.
  const [draft, setDraft] = useState<Preferences | null>(null);
  const values = draft ?? stored;
  const { target, auto, never } = values;
  const [busy, setBusy] = useState(false);
  const saving = useRef(false);
  const [notice, setNotice] = useState<SaveNotice | null>(null);

  function edit(change: Partial<Preferences>) {
    setDraft((current) => ({ ...(current ?? stored), ...change }));
    setNotice(null);
  }

  if (client === null || !client.enabled || settings === null) return null;
  const consented = client.consented;
  const into = targets(settings);
  const from = sources(settings);
  let line = '';
  if (notice?.kind === 'failed') line = notice.line;
  if (notice?.kind === 'saved') {
    if (draft !== null) line = 'Not saved yet.';
    else if (notice.values === preferenceKey(values)) line = 'Saved.';
  }

  function save() {
    if (client === null || target === null || saving.current) return;
    const change = { target, auto, never_translate: [...never] };
    const go = () => {
      if (saving.current) return;
      saving.current = true;
      setBusy(true);
      setNotice(null);
      void client.savePreferences(change).then((result) => {
        saving.current = false;
        setBusy(false);
        if (result.ok) {
          // Only the draft that went out can be cleared by this answer.
          setDraft((current) => current === draft ? null : current);
          setNotice({ kind: 'saved', values: preferenceKey(values) });
          return;
        }
        let failure = "Couldn't save. Try again.";
        if (result.failure === 'disclosure') failure = 'The translation service changed. Review it, then save again.';
        if (result.failure === 'network') failure = "Couldn't reach the server. Try again.";
        setNotice({ kind: 'failed', line: failure });
      });
    };
    // Turning automatic translation on is a first translation: the
    // disclosure comes first (design §5.2).
    if (auto && !consented) {
      client.reviewDisclosureThen(go);
      return;
    }
    go();
  }

  return (
    <section aria-labelledby={translationSettingsHeading} className="drawer-section translation-settings">
      <h3 id={translationSettingsHeading} tabIndex={-1}>Language and translation</h3>
      <p className="hint">
        Messages you translate are sent to <span className="translation-endpoint">{settings.endpoint}</span>, {localityLine(settings.locality)}. Only the words of the message are sent, not who wrote it, files, links, code or @names. Translations are machine-made and may be wrong.
      </p>
      {settings.provider_retention === undefined || settings.provider_retention === '' ? null : (
        <p className="hint">What the service keeps, in the operator&apos;s words: “{settings.provider_retention}”</p>
      )}
      {consented ? null : (
        <div className="translation-consent">
          <p>You haven&apos;t accepted this translation service yet.</p>
          <button type="button" onClick={() => { client.reviewDisclosure(); }}>Review and accept</button>
        </div>
      )}
      {guest ? (
        <p className="hint">As a guest you can translate a message from its menu. Preferences are for members.</p>
      ) : (
        <form
          onSubmit={(event) => {
            event.preventDefault();
            save();
          }}
        >
          <label htmlFor={`${id}-target`}>Preferred reading language</label>
          <select id={`${id}-target`} value={target ?? ''} onChange={(event) => { edit({ target: event.target.value }); }}>
            {into.map((code) => <option key={code} value={code}>{languageName(code)}</option>)}
          </select>
          {unsaved ? <p className="hint">Not saved yet: chosen from this device&apos;s language.</p> : null}
          <label className="check">
            <input type="checkbox" checked={auto} onChange={(event) => { edit({ auto: event.target.checked }); }} />
            Translate messages automatically
          </label>
          <fieldset className="translation-never">
            <legend>Don&apos;t translate</legend>
            <p className="hint">Languages you read. Messages in them are left as written.</p>
            <div className="translation-never-list">
              {from.map((code) => (
                <label key={code} className="check">
                  <input
                    type="checkbox"
                    checked={never.includes(code)}
                    onChange={(event) => {
                      const on = event.target.checked;
                      edit({ never: on ? [...never, code] : never.filter((c) => c !== code) });
                    }}
                  />
                  {languageName(code)}
                </label>
              ))}
            </div>
          </fieldset>
          <button type="submit" disabled={target === null} {...busyButton(busy)}>{busy ? 'Saving…' : 'Save'}</button>
          <p role="status" className="hint">{line}</p>
        </form>
      )}
    </section>
  );
}
