export const sharingLabel = 'sharing their screen';

// The roster and person tiles include the status in their own name.
// On a stream tile, the pill supplies the status to assistive technology.
export function LiveBadge({ named = false }: { readonly named?: boolean }) {
  return (
    <span className="live-badge" role={named ? undefined : 'img'} aria-label={named ? undefined : sharingLabel} aria-hidden={named || undefined}>LIVE</span>
  );
}

// The publisher's name can elide in a narrow stream tile while LIVE stays
// on the same line. Its full name is still in the text and title.
export function LivePublisher({ name }: { readonly name: string }) {
  return <span className="live-name"><span title={name}>{name} · </span><LiveBadge /></span>;
}
