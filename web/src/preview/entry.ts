// The way into Preview as member (issue #1517): a person's ⋯ menu asks to
// preview them, and the page that holds the preview does it. A context rather
// than a prop through the console, as "Add a person" is (joiningSettings.ts).
// null where the page offers no preview (the desktop's bridge has no header
// for it), so the item is not drawn. blocked, when set, is why the item is
// drawn disabled.
//
// An agent is previewed the same way (issue #3255): "Preview as this agent" on
// its card starts it with the agent as the target, and the server answers as
// the agent (#3252).
import { createContext } from 'react';

// Who a preview is of: a person or an agent, by id, with the name to show
// while it loads.
export interface PreviewEntryTarget {
  readonly id: number;
  readonly name: string;
}

export interface PreviewEntryValue {
  readonly start: (target: PreviewEntryTarget) => void;
  readonly blocked: string | null;
}

export const leaveVoiceFirst = 'Leave voice to start a preview.';

export const PreviewEntry = createContext<PreviewEntryValue | null>(null);
