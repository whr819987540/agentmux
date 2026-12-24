import { describe, expect, it } from 'vitest';
import { ListLoads } from './listLoads';

describe('R4F-16 / R4F-20: ListLoads', () => {
  it('applies answers in the order they were asked for', () => {
    const loads = new ListLoads();
    const a = loads.start();
    const b = loads.start();
    const c = loads.start();
    expect(loads.judge(a)).toBe('apply');
    expect(loads.judge(c)).toBe('apply');
    expect(loads.judge(b)).toBe('drop');
  });

  it('asks once more when a change overtook the only request', () => {
    const loads = new ListLoads();
    const a = loads.start();
    const b = loads.start();
    loads.changed();
    expect(loads.judge(a)).toBe('retry');
    const again = loads.start();
    expect(loads.judge(b)).toBe('drop');
    expect(loads.judge(again)).toBe('apply');
  });

  it('leaves it to a request sent after the change', () => {
    const loads = new ListLoads();
    const a = loads.start();
    loads.changed();
    const b = loads.start();
    expect(loads.judge(a)).toBe('drop');
    expect(loads.judge(b)).toBe('apply');
  });
});
