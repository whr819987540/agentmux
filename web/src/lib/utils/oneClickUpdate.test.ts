import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { installMemoryStorage } from '../testing/memoryStorage';
import type { UpdateStatus } from '../types';
import type { DesktopUpdateSnapshot } from './modalsTreeHelpers';
import {
  ONE_CLICK_INTENT_STORAGE_KEY,
  ONE_CLICK_INTENT_TTL_MS,
  clearOneClickIntent,
  decideOneClickResume,
  describeOneClickManualPart,
  describeOneClickNothingToDo,
  loadOneClickIntent,
  normalizeVersionTag,
  oneClickHasWork,
  planOneClickUpdate,
  saveOneClickIntent,
  type OneClickIntent,
} from './oneClickUpdate';

const SERVER_AVAILABLE: UpdateStatus = {
  current_version: 'v0.8.0',
  latest_version: 'v0.8.1',
  update_available: true,
  state: 'available',
  can_self_update: true,
};

const SERVER_CURRENT: UpdateStatus = {
  current_version: 'v0.8.1',
  latest_version: 'v0.8.1',
  update_available: false,
  state: 'up_to_date',
  can_self_update: true,
};

const DESKTOP_AVAILABLE: DesktopUpdateSnapshot = {
  current_version: 'v0.8.0',
  latest_version: 'v0.8.1',
  update_available: true,
  phase: 'available',
  can_auto_install: true,
};

const DESKTOP_CURRENT: DesktopUpdateSnapshot = {
  current_version: 'v0.8.1',
  latest_version: 'v0.8.1',
  update_available: false,
  phase: 'up_to_date',
  can_auto_install: false,
};

const INTENT: OneClickIntent = {
  serverFrom: 'v0.8.0',
  serverTarget: 'v0.8.1',
  desktopTarget: 'v0.8.1',
  createdAt: 1_000_000,
};

describe('one-click update: plan', () => {
  it('normalizes version tags', () => {
    expect(normalizeVersionTag('0.8.1')).toBe('v0.8.1');
    expect(normalizeVersionTag(' V0.8.1 ')).toBe('v0.8.1');
    expect(normalizeVersionTag('v0.8.1')).toBe('v0.8.1');
    expect(normalizeVersionTag('')).toBe('');
    expect(normalizeVersionTag(null)).toBe('');
  });

  it('updates both sides when both have an installable update', () => {
    const plan = planOneClickUpdate(SERVER_AVAILABLE, DESKTOP_AVAILABLE);
    expect(plan).toEqual({
      server: 'update',
      desktop: 'update',
      serverTarget: 'v0.8.1',
      desktopTarget: 'v0.8.1',
    });
    expect(oneClickHasWork(plan)).toBe(true);
    expect(describeOneClickNothingToDo(plan)).toBe('');
    expect(describeOneClickManualPart(plan)).toBe('');
  });

  it('marks a side that cannot install by itself as manual', () => {
    const plan = planOneClickUpdate(
      { ...SERVER_AVAILABLE, can_self_update: false },
      { ...DESKTOP_AVAILABLE, can_auto_install: false },
    );
    expect(plan.server).toBe('manual');
    expect(plan.desktop).toBe('manual');
    expect(oneClickHasWork(plan)).toBe(false);
    expect(describeOneClickNothingToDo(plan)).toContain('服务端需前往 GitHub');
    expect(describeOneClickNothingToDo(plan)).toContain('桌面客户端需前往 GitHub');
  });

  it('says both are current only when both checks confirmed it', () => {
    expect(describeOneClickNothingToDo(planOneClickUpdate(SERVER_CURRENT, DESKTOP_CURRENT))).toBe(
      '服务端与桌面客户端均已是最新版本',
    );
    // A failed / missing check is "unknown", never "up to date".
    expect(
      describeOneClickNothingToDo(
        planOneClickUpdate(SERVER_CURRENT, { ...DESKTOP_CURRENT, phase: 'error' }),
      ),
    ).toBe('未能获取桌面客户端的最新版本信息，请稍后重试');
    expect(describeOneClickNothingToDo(planOneClickUpdate(null, null))).toBe(
      '未能获取服务端与桌面客户端的最新版本信息，请稍后重试',
    );
    expect(planOneClickUpdate({ ...SERVER_CURRENT, state: 'idle' }, DESKTOP_CURRENT).server).toBe(
      'unknown',
    );
  });

  it('still has work when only one side can update', () => {
    const desktopOnly = planOneClickUpdate(SERVER_CURRENT, DESKTOP_AVAILABLE);
    expect(desktopOnly.server).toBe('current');
    expect(desktopOnly.desktop).toBe('update');
    expect(oneClickHasWork(desktopOnly)).toBe(true);

    const serverOnly = planOneClickUpdate(SERVER_AVAILABLE, {
      ...DESKTOP_AVAILABLE,
      can_auto_install: false,
    });
    expect(oneClickHasWork(serverOnly)).toBe(true);
    expect(describeOneClickManualPart(serverOnly)).toContain('桌面客户端无法自动安装');
  });
});

describe('one-click update: saved intent', () => {
  beforeEach(() => {
    installMemoryStorage(vi.stubGlobal);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('round-trips through localStorage and normalizes versions', () => {
    saveOneClickIntent({ ...INTENT, serverTarget: '0.8.1' });
    expect(loadOneClickIntent(INTENT.createdAt + 1000)).toEqual(INTENT);
    clearOneClickIntent();
    expect(localStorage.getItem(ONE_CLICK_INTENT_STORAGE_KEY)).toBeNull();
    expect(loadOneClickIntent(INTENT.createdAt)).toBeNull();
  });

  it('drops an expired or malformed intent', () => {
    saveOneClickIntent(INTENT);
    expect(loadOneClickIntent(INTENT.createdAt + ONE_CLICK_INTENT_TTL_MS + 1)).toBeNull();
    expect(localStorage.getItem(ONE_CLICK_INTENT_STORAGE_KEY)).toBeNull();

    localStorage.setItem(ONE_CLICK_INTENT_STORAGE_KEY, '{not json');
    expect(loadOneClickIntent(INTENT.createdAt)).toBeNull();
    expect(localStorage.getItem(ONE_CLICK_INTENT_STORAGE_KEY)).toBeNull();

    localStorage.setItem(ONE_CLICK_INTENT_STORAGE_KEY, JSON.stringify({ createdAt: 1 }));
    expect(loadOneClickIntent(1)).toBeNull();

    // A clock that went backwards must not keep an intent alive forever.
    saveOneClickIntent(INTENT);
    expect(loadOneClickIntent(INTENT.createdAt - 1)).toBeNull();
  });
});

describe('one-click update: resume decision', () => {
  it('starts the desktop step once the server is on the target version', () => {
    expect(
      decideOneClickResume(INTENT, { ...SERVER_CURRENT, state: 'idle' }, false),
    ).toEqual({ kind: 'desktop', intent: INTENT });
    // Even a later check error on the new server does not cancel it.
    expect(
      decideOneClickResume(INTENT, { ...SERVER_CURRENT, state: 'error', last_error: 'x' }, false)
        .kind,
    ).toBe('desktop');
  });

  it('waits while the server update is still running', () => {
    for (const state of ['checking', 'downloading', 'installing', 'restarting'] as const) {
      expect(decideOneClickResume(INTENT, { ...SERVER_AVAILABLE, state }, false).kind).toBe('wait');
    }
    // An `available` frame that predates the apply request, in the page that sent it.
    expect(decideOneClickResume(INTENT, SERVER_AVAILABLE, true).kind).toBe('wait');
  });

  it('aborts when the server update failed or never happened', () => {
    const failed = decideOneClickResume(
      INTENT,
      { ...SERVER_AVAILABLE, state: 'error', last_error: 'sha mismatch' },
      true,
    );
    expect(failed).toEqual({
      kind: 'abort',
      reason: '服务端更新失败（sha mismatch），已取消桌面客户端更新',
    });

    const never = decideOneClickResume(INTENT, SERVER_AVAILABLE, false);
    expect(never.kind).toBe('abort');
    expect(never.kind === 'abort' && never.reason).toContain('服务端未更新到 v0.8.1');
  });

  it('does nothing without an intent or a status', () => {
    expect(decideOneClickResume(null, SERVER_CURRENT, false).kind).toBe('none');
    expect(decideOneClickResume(INTENT, null, false).kind).toBe('none');
  });
});
