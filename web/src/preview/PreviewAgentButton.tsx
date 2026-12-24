// "Preview as this agent" (issue #3255, 03-design.md §5.6): on an agent's
// card, it opens the existing preview with the agent as the target (#3252).
// Drawn only where the page offers a preview (PreviewEntry), and disabled,
// with the reason, while that is blocked. The server decides again whether
// this agent may be previewed by this caller.
import { useContext } from 'react';
import { PreviewEntry, type PreviewEntryTarget } from './entry';

export const previewAgentLabel = 'Preview as this agent';

export function PreviewAgentButton({ agent }: { readonly agent: PreviewEntryTarget }) {
  const entry = useContext(PreviewEntry);
  if (entry === null) return null;
  return (
    <button
      type="button"
      className="preview-agent-start"
      aria-label={`${previewAgentLabel}: ${agent.name}`}
      disabled={entry.blocked !== null}
      title={entry.blocked ?? undefined}
      onClick={() => {
        entry.start({ id: agent.id, name: agent.name });
      }}
    >
      {previewAgentLabel}
    </button>
  );
}
