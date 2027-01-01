import { dismissOnEscape, focusWasLost } from './pageModal';
import { BlockToggle } from './blocks';
import { useCallback, useEffect, useId, useRef, useState, type KeyboardEvent } from 'react';
import { Avatar } from './Icons';
import { IdentityMarks } from './Identity';
import { MessageAction } from './dm/MessageAction';
import { longPressMs } from './MessageMenu';
import type { IdentityInput } from './identityMarks';
import type { Entry } from './agents/join';
import type { Person } from './useLiveChannel';

const openedEvent = 'conch-profile-card-open';

type ProfilePerson = (Person | Entry) & IdentityInput;

function present(person: ProfilePerson): person is Entry & IdentityInput {
  return 'state' in person && 'live' in person && typeof person.live === 'number';
}

// ProfileCard opens a read-only, non-modal disclosure from a person's name.
// Every value comes from the opening surface; an Entry alone adds its
// already-held presence. Controlled open state lets a member row move between
// presence groups without closing the card.
export function ProfileCard({ id, person, avatar, viewer, name: surfaceName, className = '', open, onOpenChange, onDisappear, describedBy }: {
  readonly id: number;
  readonly person: ProfilePerson | undefined;
  readonly avatar?: string | null;
  readonly viewer?: number;
  readonly name?: string;
  readonly className?: string;
  readonly open?: boolean;
  readonly onOpenChange?: (open: boolean) => void;
  // The owning surface names a focus target that outlives a disappearing row.
  readonly onDisappear?: () => void;
  // An element outside the card that describes it, such as the row's You
  // badge when the card is the viewer's own (#2071), so a screen reader still
  // hears it on the dialog without a second visible badge.
  readonly describedBy?: string;
}) {
  const [ownOpen, setOwnOpen] = useState(false);
  const shown = open ?? ownOpen;
  const opener = useRef<HTMLButtonElement>(null);
  const card = useRef<HTMLDivElement>(null);
  const closeButton = useRef<HTMLButtonElement>(null);
  const openNow = useRef(shown);
  openNow.current = shown;
  const disappear = useRef(onDisappear);
  disappear.current = onDisappear;
  const hadPerson = useRef(person !== undefined);
  // When the current touch on the name began, and whether a touch that ended
  // was a long press: the row's menu took that gesture (useOpeners), so its
  // trailing click is not a tap on the name.
  const touchStarted = useRef<number | null>(null);
  const longPressed = useRef(false);
  const key = useId();
  const titleId = `${key}-name`;
  const cardId = `${key}-card`;
  const name = surfaceName ?? (person === undefined || person.name.trim() === '' ? `#${String(id)}` : person.name);
  const shownPerson: ProfilePerson = person ?? { name, kind: null };

  const change = useCallback((next: boolean) => {
    if (open === undefined) setOwnOpen(next);
    onOpenChange?.(next);
  }, [open, onOpenChange]);
  const close = useCallback(() => {
    if (!openNow.current) return;
    openNow.current = false;
    change(false);
    if (focusWasLost(card.current)) opener.current?.focus();
  }, [change]);
  const show = () => {
    if (shown) {
      close();
      return;
    }
    openNow.current = true;
    change(true);
    document.dispatchEvent(new CustomEvent(openedEvent, { detail: key }));
  };

  useEffect(() => {
    if (!shown) return;
    closeButton.current?.focus();
    const outside = (event: Event) => {
      const target = event.target;
      if (target instanceof Node && (card.current?.contains(target) === true || opener.current?.contains(target) === true)) return;
      close();
    };
    const another = (event: Event) => {
      if (event instanceof CustomEvent && event.detail !== key) close();
    };
    document.addEventListener('pointerdown', outside);
    document.addEventListener('mousedown', outside);
    document.addEventListener('touchstart', outside);
    document.addEventListener(openedEvent, another);
    return () => {
      document.removeEventListener('pointerdown', outside);
      document.removeEventListener('mousedown', outside);
      document.removeEventListener('touchstart', outside);
      document.removeEventListener(openedEvent, another);
    };
  }, [shown, close, key]);

  useEffect(() => {
    if (hadPerson.current && person === undefined) close();
    hadPerson.current = person !== undefined;
  }, [person, close]);

  useEffect(() => () => {
    if (openNow.current) disappear.current?.();
  }, []);

  function keyDown(event: KeyboardEvent<HTMLDivElement>) {
    if (event.key === 'Escape') {
      dismissOnEscape(event, close);
      return;
    }
    if (event.key !== 'Tab' || event.defaultPrevented || event.nativeEvent.isComposing) return;
    // Tab moves among the card's own controls (the Message action, then Close)
    // and leaves the card only past either end of them.
    const controls = [...event.currentTarget.querySelectorAll<HTMLElement>('button:not([disabled])')];
    const edge = event.shiftKey ? controls[0] : controls[controls.length - 1];
    if (controls.length > 1 && document.activeElement !== edge) return;
    event.preventDefault();
    event.stopPropagation();
    close();
  }

  return (
    <span className={`profile-card-disclosure ${className}`.trim()}>
      <button
        ref={opener}
        type="button"
        className="profile-card-name"
        aria-haspopup="dialog"
        aria-expanded={shown}
        {...(shown ? { 'aria-controls': cardId } : {})}
        onTouchStart={() => {
          touchStarted.current = Date.now();
          longPressed.current = false;
        }}
        onTouchEnd={() => {
          const started = touchStarted.current;
          touchStarted.current = null;
          longPressed.current = started !== null && Date.now() - started >= longPressMs;
        }}
        onTouchCancel={() => {
          touchStarted.current = null;
        }}
        onClick={() => {
          // A long press opened the row's menu. Its trailing click must not
          // open a card and take focus from the menu, whatever the compatibility
          // mousedown between them did to the menu (#1544). The gesture, not
          // the menu's presence, decides, and it is spent once.
          if (longPressed.current) {
            longPressed.current = false;
            return;
          }
          show();
        }}
      >
        {name}
      </button>
      {shown ? (
        <div ref={card} id={cardId} role="dialog" aria-modal="false" aria-labelledby={titleId} aria-describedby={describedBy} className="profile-card" onKeyDown={keyDown}>
          <div className="profile-card-person">
            <Avatar id={id} name={name} avatar={avatar} />
            <div>
              <strong id={titleId}>{name}</strong>
              {shownPerson.kind === 'human' || shownPerson.kind === 'agent' ? (
                <span className="profile-card-kind">{shownPerson.kind === 'agent' ? 'Agent' : 'Person'}</span>
              ) : null}
            </div>
          </div>
          <div className="profile-card-marks">
            <IdentityMarks {...shownPerson} id={id} viewer={viewer} />
          </div>
          {present(shownPerson) ? (
            <p className="profile-card-presence">
              {shownPerson.state}{shownPerson.live > 1 ? ` (${String(shownPerson.live)} sessions)` : ''}
            </p>
          ) : null}
          {/* reserve: an open card keeps its size when the inbox becomes ready (issue #2702). */}
          <MessageAction reserve id={id} name={name} person={shownPerson} viewer={viewer} onOpened={() => {
            openNow.current = false;
            change(false);
            return opener.current;
          }} />
          <BlockToggle id={id} name={name} viewer={viewer} />
          <button ref={closeButton} type="button" className="profile-card-close" onClick={close}>Close</button>
        </div>
      ) : null}
    </span>
  );
}
