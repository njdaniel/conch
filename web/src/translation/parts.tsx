// A translation's body (design §4.2): its ordered parts, drawn by kind. This
// is the no-link render path beside Linkified. A `text` part is provider
// output and is plain text only: no linking (a URL in it stays text, so a
// provider cannot add a link), no mention or emoji parsing, no Markdown. The
// other kinds are spans of the original, verbatim, drawn as the original
// draws them; a spoiler's parts stay behind the same Spoiler control.
import type { ReactNode } from 'react';
import { CodeBlock, LinkText } from '../Linkified';
import { Spoiler } from '../Spoiler';
import type { TranslationPartV1, TranslationSpoilerPartV1 } from '../schema/generated';

function part(p: TranslationPartV1 | TranslationSpoilerPartV1, key: string): ReactNode {
  switch (p.kind) {
    case 'text':
    case 'mention':
    case 'emoji':
      return 'text' in p ? <span key={key}>{p.text}</span> : null;
    case 'link':
      return 'text' in p ? <LinkText key={key} text={p.text} /> : null;
    case 'code':
      return 'text' in p ? <code key={key}>{p.text}</code> : null;
    case 'code_block':
      return 'text' in p ? <CodeBlock key={key} text={p.text} /> : null;
    case 'spoiler':
      // A spoiler inside a spoiler is refused by the schema; drawn as nothing.
      return 'parts' in p ? <Spoiler key={key}>{p.parts.map((inner, i) => part(inner, `${key}-${String(i)}`))}</Spoiler> : null;
    default:
      return null;
  }
}

export function TranslationParts({ parts }: { readonly parts: readonly TranslationPartV1[] }) {
  return <>{parts.map((p, i) => part(p, String(i)))}</>;
}

// partsText is what Copy text copies of a translation: the parts' text in
// order, a spoiler marked as the original marks one.
export function partsText(parts: readonly (TranslationPartV1 | TranslationSpoilerPartV1)[]): string {
  return parts.map((p) => {
    if ('parts' in p) return `||${partsText(p.parts)}||`;
    if (p.kind === 'code') return `\`${p.text}\``;
    if (p.kind === 'code_block') return `\n\`\`\`\n${p.text}\n\`\`\`\n`;
    return p.text;
  }).join('');
}
