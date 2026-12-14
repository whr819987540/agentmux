import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { DEFAULT_PREFERENCES, appStore } from '../stores/app.svelte';
import type { Workspace } from '../types';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import TopStatusBar from './TopStatusBar.svelte';

const workspace: Workspace = {
  id: 'ws-1',
  name: 'Research',
  color: '#e67',
  description: '',
  sort_order: 0,
  members: [],
  created_at: '',
  updated_at: '',
};

describe('TopStatusBar: reopening a folded sidebar', () => {
  let target: HTMLDivElement;
  let instance: Record<string, unknown> | null = null;

  function render(): void {
    instance = mount(TopStatusBar, { target, props: { onRequestKill: () => {} } });
    flushSync();
  }

  beforeEach(() => {
    target = document.createElement('div');
    document.body.appendChild(target);
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    appStore.workspaces = [workspace];
    appStore.activeWorkspaceId = 'ws-1';
    appStore.sidebarCollapsed = false;
  });

  afterEach(() => {
    if (instance) unmount(instance);
    instance = null;
    appStore.sidebarCollapsed = false;
    appStore.activeWorkspaceId = '';
    appStore.workspaces = [];
    target.remove();
  });

  it('shows no expand button while the sidebar is open', () => {
    render();
    expect(target.querySelector('.sidebar-expand-btn')).toBeNull();
    expect(target.querySelector('button.ws-context-pill')).toBeNull();
  });

  it('reopens the sidebar from the top-left button without leaving the workspace', () => {
    appStore.sidebarCollapsed = true;
    render();
    const btn = target.querySelector<HTMLButtonElement>('.sidebar-expand-btn');
    expect(btn).not.toBeNull();
    expect(btn?.title).toContain('Research');
    expect(btn?.title).toContain('Ctrl+Shift+B');
    btn?.click();
    flushSync();
    expect(appStore.sidebarCollapsed).toBe(false);
    expect(appStore.activeWorkspaceId).toBe('ws-1');
    expect(target.querySelector('.sidebar-expand-btn')).toBeNull();
  });

  it('reopens the sidebar from the workspace pill', () => {
    appStore.sidebarCollapsed = true;
    render();
    const pill = target.querySelector<HTMLButtonElement>('button.ws-context-pill');
    expect(pill?.textContent).toContain('Research');
    pill?.click();
    flushSync();
    expect(appStore.sidebarCollapsed).toBe(false);
    expect(appStore.activeWorkspaceId).toBe('ws-1');
  });
});
