export function renderErrorName(error: unknown): string {
  try {
    const name = error instanceof Error ? error.name : 'unknown';
    if (typeof name === 'string' && name.length <= 64 && /^[A-Za-z_$][A-Za-z0-9_$]*$/.test(name)) return name;
  } catch {
    // Reading a custom name can throw.
  }
  return 'unknown';
}

export function reportRenderError(error: unknown): void {
  console.error(`Conch render error: ${renderErrorName(error)}`);
}
