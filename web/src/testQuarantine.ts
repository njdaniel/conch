// The flake quarantine for the unit tests (issue #2367). The web CI job sets
// CONCH_QUARANTINE_VITEST to the vitest ids on ci/quarantine.yml, one per
// line, each the test file relative to web/ and the full test name:
// "src/chat/list.test.tsx > list > scrolls" (scripts/quarantine.sh skip
// vitest). vite.config.ts hands them over and loads this file only when there
// are some. A test is skipped when its file and its full name both match, so
// a test of the same name in another file still runs: vitest's own name
// pattern cannot name a file. The nightly quarantine workflow runs these
// tests without the variable.
import { beforeEach, inject } from 'vitest';

declare module 'vitest' {
  export interface ProvidedContext {
    quarantine: string[];
  }
}

const quarantined = new Set(inject('quarantine'));

beforeEach((context) => {
  const { task } = context;
  if (quarantined.has(`${task.file.name} > ${task.fullTestName}`)) {
    context.skip('quarantined in ci/quarantine.yml');
  }
});
