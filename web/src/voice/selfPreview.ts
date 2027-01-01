// How the sharer's own preview is played (#2878): one picture a second, not
// each of the capture's sixty. A playing <video> costs the page and the
// browser's GPU process work for every frame, however small it is drawn; a
// paused one keeps its last picture and costs nothing that can be measured.
// So the video plays until its next picture is on it, is paused, and plays
// again a second later. The capture is not touched: a clone, a constraint or a
// second sink on it could restart what is sent (#2752).
//
// While no picture comes (a still screen, a capture the system paused) the
// video stays playing, with its last picture, and shows the next one at once.

// The time a picture stays.
export const selfPreviewEvery = 1000;

// playSelfPreview plays video that way while shown, and pauses it otherwise.
// It returns the stop, which leaves no timer, callback or listener. In Picture
// in Picture, which the browser itself offers, every picture is played, page
// hidden or not. A browser that can't say when a picture is on the video
// (requestVideoFrameCallback) plays them all, as its autoplay does.
export function playSelfPreview(video: HTMLVideoElement, shown: boolean): () => void {
  if (typeof video.requestVideoFrameCallback !== 'function') return () => undefined;
  let timer: number | null = null;
  let picture: number | null = null;
  const inWindow = (): boolean => document.pictureInPictureElement === video;
  // A play that a pause or a new capture cuts short rejects: the next is due anyway.
  const play = (): void => { void Promise.resolve(video.play()).catch(() => undefined); };
  const rest = (): void => {
    if (timer !== null) window.clearTimeout(timer);
    if (picture !== null) video.cancelVideoFrameCallback(picture);
    timer = null;
    picture = null;
  };
  const next = (): void => {
    rest();
    picture = video.requestVideoFrameCallback(() => {
      picture = null;
      video.pause();
      timer = window.setTimeout(next, selfPreviewEvery);
    });
    play();
  };
  const start = (): void => {
    rest();
    if (inWindow()) play();
    else if (shown) next();
    else video.pause();
  };
  // Paused by the browser while a picture is awaited: tried again, not frozen.
  const paused = (): void => {
    if (picture !== null && timer === null && video.paused) timer = window.setTimeout(next, selfPreviewEvery);
  };
  // A new capture plays by itself (autoplay): not where nobody sees it.
  const played = (): void => {
    if (!shown && !inWindow()) video.pause();
  };
  video.addEventListener('pause', paused);
  video.addEventListener('play', played);
  video.addEventListener('enterpictureinpicture', start);
  video.addEventListener('leavepictureinpicture', start);
  start();
  return () => {
    rest();
    video.removeEventListener('pause', paused);
    video.removeEventListener('play', played);
    video.removeEventListener('enterpictureinpicture', start);
    video.removeEventListener('leavepictureinpicture', start);
  };
}
