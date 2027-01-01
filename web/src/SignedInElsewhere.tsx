// The page for someone who pressed Sign in after another tab of this browser
// had signed someone in (issue #3931). The tabs of a browser share one
// sign-in, so going on here means going on as that person: the page says who,
// and waits for a button. Nothing typed on the sign-in page was sent, and it
// is gone with that page.
import { useLayoutEffect, useRef } from 'react';

export function SignedInElsewhere({
  origin,
  name,
  onContinue,
  onBack,
}: {
  readonly origin: string;
  readonly name: string;
  readonly onContinue: () => void;
  readonly onBack: () => void;
}) {
  // Focus goes to the heading, not to a button: a second Enter from the
  // sign-in form must not answer for the person.
  const heading = useRef<HTMLHeadingElement>(null);
  useLayoutEffect(() => {
    heading.current?.focus();
  }, []);

  return (
    <main className="signin" aria-labelledby="elsewhere-heading">
      <h1 id="elsewhere-heading" ref={heading} tabIndex={-1}>
        This browser is signed in as {name}
      </h1>
      <p>
        Server: <code>{origin}</code>
      </p>
      <p>
        Someone signed in as <strong>{name}</strong> in another tab. The tabs of a browser share one sign-in, so what you
        typed here was not sent.
      </p>
      <p>To sign in as someone else, sign out first: continue as {name}, then choose Sign out in Settings.</p>
      <div className="actions">
        <button type="button" onClick={onContinue}>
          Continue as {name}
        </button>
        <button type="button" onClick={onBack}>
          Go back
        </button>
      </div>
    </main>
  );
}
