// A launcher can close its output pipes while Conch is still running.
// Keep a failed log write from becoming an uncaught exception.
process.stdout.on('error', () => undefined);
process.stderr.on('error', () => undefined);
