// closeAll (fixtures.ts) closes a context only once its pages are gone, in both
// of its ways (issue #3072). Playwright zips a context's trace in
// context.close(); a page still open then goes on writing its sockets' frames to
// a file of that trace, and the test fails at teardown with "file data stream
// has unexpected number of bytes". Whether a frame lands in that moment is
// luck, so this pins the order instead: no page open when the context closes.
// The page's beforeunload handler takes a while, as on a loaded machine.
import { closeAll, expect, test } from './fixtures';

const ways = [
  { name: 'a plain close', options: {}, beforeUnload: false },
  { name: 'a close with beforeunload, as leave in people.ts does', options: { runBeforeUnload: true }, beforeUnload: true },
] as const;

for (const way of ways) {
  test(`closeAll closes every page before the context: ${way.name}`, { tag: '@cross' }, async ({ browser }) => {
    const context = await browser.newContext();
    const pages = [await context.newPage(), await context.newPage()];
    const said: string[] = [];
    for (const page of pages) {
      page.on('console', (m) => said.push(m.text()));
      await page.evaluate(() => {
        window.addEventListener('beforeunload', () => {
          console.log('beforeunload ran');
          const until = performance.now() + 300;
          while (performance.now() < until);
        });
      });
    }

    const close = context.close.bind(context);
    let openAtClose: number | undefined;
    context.close = (options) => {
      openAtClose = pages.filter((page) => !page.isClosed()).length;
      return close(options);
    };
    await closeAll(context, way.options);

    expect(openAtClose, 'pages open when the context closed').toBe(0);
    expect(said, 'the beforeunload handlers that ran').toEqual(way.beforeUnload ? pages.map(() => 'beforeunload ran') : []);
  });
}
