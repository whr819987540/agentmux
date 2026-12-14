/**
 * R3-M-12: a scriptable `window.matchMedia` for the layout queries (utils/responsiveLayout.ts):
 * tests set "narrow" / "touch" and flip them to fire `change` like a rotation or a resize.
 */
import { NARROW_LAYOUT_QUERY, TOUCH_INPUT_QUERY } from '../utils/responsiveLayout';

export interface FakeMediaState {
  narrow: boolean;
  touch: boolean;
}

class FakeMediaQueryList {
  private listeners = new Set<() => void>();
  constructor(
    public media: string,
    private read: () => boolean,
  ) {}
  get matches(): boolean {
    return this.read();
  }
  addEventListener(_type: 'change', cb: () => void): void {
    this.listeners.add(cb);
  }
  removeEventListener(_type: 'change', cb: () => void): void {
    this.listeners.delete(cb);
  }
  get listenerCount(): number {
    return this.listeners.size;
  }
  fire(): void {
    for (const cb of Array.from(this.listeners)) cb();
  }
}

export function installMatchMedia(
  stub: (name: string, value: unknown) => unknown,
  initial: Partial<FakeMediaState> = {},
): { set(next: Partial<FakeMediaState>): void; lists: FakeMediaQueryList[] } {
  const state: FakeMediaState = { narrow: false, touch: false, ...initial };
  const lists: FakeMediaQueryList[] = [];
  stub('matchMedia', (query: string) => {
    const read =
      query === NARROW_LAYOUT_QUERY
        ? () => state.narrow
        : query === TOUCH_INPUT_QUERY
          ? () => state.touch
          : () => false;
    const list = new FakeMediaQueryList(query, read);
    lists.push(list);
    return list;
  });
  return {
    lists,
    set(next) {
      // Like a browser: only the lists whose result flipped fire `change`.
      const before = lists.map((l) => l.matches);
      Object.assign(state, next);
      lists.forEach((list, i) => {
        if (list.matches !== before[i]) list.fire();
      });
    },
  };
}
