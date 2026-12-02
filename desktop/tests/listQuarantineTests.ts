import { createVitest } from 'vitest/node';

const file = process.argv[2];
if (!file) throw new Error('Expected a desktop unit test file');

const vitest = await createVitest({ config: 'vitest.config.ts', watch: false, silent: true });
try {
  const { testModules, unhandledErrors } = await vitest.collect([file], { staticParse: false });
  if (unhandledErrors.length > 0) {
    throw new AggregateError(unhandledErrors, `Could not collect Vitest tests in ${file}`);
  }
  // Vitest's list command filters out skipped tests, including it.runIf(false).
  const tests = testModules.flatMap((module) =>
    Array.from(module.children.allTests(), (test) => ({ file: module.moduleId, name: test.fullName })),
  );
  console.log(JSON.stringify(tests));
} finally {
  await vitest.close();
}
