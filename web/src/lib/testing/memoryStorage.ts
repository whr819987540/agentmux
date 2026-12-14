/**
 * An in-memory Web Storage for tests. Newer Node versions define their own (file-backed,
 * often unusable) `localStorage` / `sessionStorage` globals that shadow jsdom's, so tests
 * that depend on storage install this one with `vi.stubGlobal`.
 */
export class MemoryStorage implements Storage {
  private map = new Map<string, string>();

  get length(): number {
    return this.map.size;
  }

  clear(): void {
    this.map.clear();
  }

  getItem(key: string): string | null {
    return this.map.has(key) ? (this.map.get(key) as string) : null;
  }

  key(index: number): string | null {
    return Array.from(this.map.keys())[index] ?? null;
  }

  removeItem(key: string): void {
    this.map.delete(key);
  }

  setItem(key: string, value: string): void {
    this.map.set(key, String(value));
  }
}

/** Installs fresh in-memory localStorage and sessionStorage globals. */
export function installMemoryStorage(stub: (name: string, value: unknown) => unknown): {
  local: MemoryStorage;
  session: MemoryStorage;
} {
  const local = new MemoryStorage();
  const session = new MemoryStorage();
  stub('localStorage', local);
  stub('sessionStorage', session);
  return { local, session };
}
