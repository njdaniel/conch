export function expectNoLeakedTokens(lines: readonly string[], secrets: readonly string[]): void {
  for (const secret of secrets) {
    const matches = lines.flatMap((line, index) => line.includes(secret) ? [index + 1] : []);
    if (matches.length > 0) {
      throw new Error(`a token matched ${String(matches.length)} captured log or console line(s) at line(s) ${matches.join(', ')}; matched text omitted`);
    }
  }
}
