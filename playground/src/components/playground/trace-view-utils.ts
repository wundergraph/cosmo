export function excludesLoadStats(headers: string): boolean {
  try {
    return Object.entries(JSON.parse(headers)).some(
      ([name, value]) =>
        name.toLowerCase() === 'x-wg-trace' &&
        (Array.isArray(value) ? value.includes('exclude_load_stats') : value === 'exclude_load_stats'),
    );
  } catch {
    return false;
  }
}
