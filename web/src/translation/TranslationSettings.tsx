// Settings → Language and translation (design §5.2, §6.1; UX-07, UX-08,
// UX-22): where translation runs and what it keeps, and the person's one
// preference, stored on the server so every client follows it. Hidden
// entirely while the server has no provider or its switch is off: no control
// for a feature that does not exist (UX-07).
import { useEffect, useId, useRef, useState } from 'react';
import { translationSettingsHeading } from './About';
import { useTranslation } from './context';
import { defaultTarget, languageName, sources, targets, uiLocales } from './languages';
import { localityLine } from './Sheets';
import { busyButton } from '../busyButton';

export function TranslationSettings({ guest = false }: { readonly guest?: boolean }) {
  const { client, snapshot } = useTranslation();
  const id = useId();
  const { settings, prefs } = snapshot;
  const saved = prefs?.target ?? (settings === null ? null : defaultTarget(settings, uiLocales()));
  const [target, setTarget] = useState<string | null>(saved);
  const [auto, setAuto] = useState(prefs?.auto ?? false);
  const [never, setNever] = useState<readonly string[]>(prefs?.never_translate ?? (saved === null ? [] : [saved]));
  const [busy, setBusy] = useState(false);
  const [line, setLine] = useState('');
  // What the server holds replaces the form when it changes, unless the
  // person has edits not yet saved: a background read (a reconnect, the
  // language list arriving) never throws away what they chose.
  const edited = useRef(false);
  const held = JSON.stringify([saved, prefs?.auto ?? false, prefs?.never_translate ?? null]);
  useEffect(() => {
    if (edited.current) return;
    setTarget(saved);
    setAuto(prefs?.auto ?? false);
    setNever(prefs?.never_translate ?? (saved === null ? [] : [saved]));
    // held stands for prefs and saved: the effect runs when what they hold
    // changes, not when a read hands back the same preference anew.
  }, [held]);

  if (client === null || !client.enabled || settings === null) return null;
  const consented = client.consented;
  const into = targets(settings);
  const from = sources(settings);
  const unsaved = prefs?.target === undefined;

  function save() {
    if (client === null || target === null || busy) return;
    const change = { target, auto, never_translate: [...never] };
    const go = () => {
      setBusy(true);
      setLine('');
      void client.savePreferences(change).then((result) => {
        setBusy(false);
        if (result.ok) {
          edited.current = false;
          setLine('Saved.');
        }
        else if (result.failure === 'disclosure') setLine('The translation service changed. Review it, then save again.');
        else if (result.failure === 'network') setLine("Couldn't reach the server. Try again.");
        else setLine("Couldn't save. Try again.");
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
          <select id={`${id}-target`} value={target ?? ''} onChange={(event) => { edited.current = true; setTarget(event.target.value); }}>
            {into.map((code) => <option key={code} value={code}>{languageName(code)}</option>)}
          </select>
          {unsaved ? <p className="hint">Not saved yet: chosen from this device&apos;s language.</p> : null}
          <label className="check">
            <input type="checkbox" checked={auto} onChange={(event) => { edited.current = true; setAuto(event.target.checked); }} />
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
                      edited.current = true;
                      setNever((list) => (on ? [...list, code] : list.filter((c) => c !== code)));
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
