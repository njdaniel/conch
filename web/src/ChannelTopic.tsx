import { useId, useLayoutEffect, useRef, useState } from 'react';
import { Glyph } from './Icons';

export function ChannelTopic({ channel, topic }: { readonly channel: number | string; readonly topic?: string }) {
  if (topic === undefined || topic === '') return null;
  return <Topic key={JSON.stringify([channel, topic])} text={topic} />;
}

function Topic({ text }: { readonly text: string }) {
  const id = useId();
  const paragraph = useRef<HTMLParagraphElement>(null);
  const [expanded, setExpanded] = useState(false);
  const [cut, setCut] = useState(false);

  useLayoutEffect(() => {
    const el = paragraph.current;
    if (el === null || expanded) return;
    const measure = () => { setCut(el.scrollHeight > el.clientHeight); };
    measure();
    if (typeof ResizeObserver !== 'function') return;
    const watch = new ResizeObserver(measure);
    watch.observe(el);
    return () => { watch.disconnect(); };
  }, [expanded]);

  return (
    <>
      <p id={id} ref={paragraph} className="channel-topic" dir="auto" data-expanded={expanded}>{text}</p>
      {cut || expanded ? (
        <button type="button" className="icon-button quiet channel-topic-toggle" aria-label={expanded ? 'Hide topic' : 'Show topic'} aria-controls={id} aria-expanded={expanded} onClick={() => { setExpanded(!expanded); }}>
          <Glyph name={expanded ? 'chevronUp' : 'chevronDown'} />
        </button>
      ) : null}
    </>
  );
}
