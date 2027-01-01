// The two ways from a message's translation line to Settings → Language and
// translation (issue #2863, design §5.2, §6.2): "About translation", on a
// translated message, for the explanation of where its text went; and
// "Translation settings", where the setting is what stands in the way. The
// section says it once for the whole page, so nothing is written twice here.
// The lobby opens it and gives focus back; where there is no lobby, nothing is
// drawn.
import { useContext } from 'react';
import { Glyph } from '../Icons';
import { OpenTranslationSettings } from '../joiningSettings';

// The section's heading, which takes focus.
export const translationSettingsHeading = 'translation-settings-heading';

export function AboutTranslation() {
  const open = useContext(OpenTranslationSettings);
  if (open === null) return null;
  // A sign after the words, not a third text on every translated message: the
  // line is one line on a phone.
  return (
    <button type="button" className="link-button translation-about" aria-label="About translation" title="About translation" onClick={(event) => { open(event.currentTarget); }}>
      <Glyph name="info" />
    </button>
  );
}

export function TranslationSettingsLink() {
  const open = useContext(OpenTranslationSettings);
  if (open === null) return null;
  return (
    <>
      <span aria-hidden="true"> · </span>
      <button type="button" className="link-button" onClick={(event) => { open(event.currentTarget); }}>Translation settings</button>
    </>
  );
}
