// What translation says once per conversation rather than per message
// (design §6.2, §6.5): the channel's translation is off; auto mode gave up
// ("Translation is unavailable right now", one banner, not one per message);
// or the provider changed and auto mode waits for the new disclosure. It sits
// under the conversation header and never covers the composer.
import { useTranslation } from './context';

export function TranslationNotes({ channelId }: { readonly channelId: number | undefined }) {
  const { client, snapshot } = useTranslation();
  if (client === null || channelId === undefined || !client.enabled) return null;
  if (snapshot.off.has(channelId)) return <p className="hint translation-note">Translation is off in this channel</p>;
  const waiting = snapshot.prefs?.auto === true && !client.consented;
  return (
    <>
      {snapshot.banner.has(channelId) ? (
        <p className="banner translation-note translation-unavailable" role="status">Translation is unavailable right now. Messages are shown as written.</p>
      ) : null}
      {waiting ? (
        <div className="banner translation-note">
          <p>The translation service changed. Automatic translation is paused until you review it.</p>
          <button type="button" onClick={() => { client.reviewDisclosure(); }}>Review</button>
        </div>
      ) : null}
    </>
  );
}
