// The flake quarantine for desktop Vitest (issue #2423). The desktop CI jobs
// set CONCH_QUARANTINE_DESKTOP_VITEST to ids from ci/quarantine.yml, one per
// line, each the test file relative to desktop/ and the full test name:
// "tests/unit/list.test.ts > list > scrolls" (scripts/quarantine.sh skip
// desktop-vitest). The Vitest configs load this file only when there are some.
// Matching both file and full name keeps a same-named test in another file
// running. The nightly quarantine workflow runs unit entries without the variable.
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
