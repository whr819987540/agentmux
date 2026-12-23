import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  DEFAULT_PREFERENCES,
  DEFAULT_PROFILES,
  appStore,
  buildQuickProjectDeriveValues,
} from '../stores/app.svelte';
import type { ProjectInfo, Workspace } from '../types';
import DeriveModal from './DeriveModal.svelte';
import TreeSidebar from './TreeSidebar.svelte';
import WorkspaceModal from './WorkspaceModal.svelte';

const PROJECTS: ProjectInfo[] = [
  {
    name: 'agentmux',
    path: '~/projects/agentmux',
    expanded_path: '/home/u/projects/agentmux',
    color: '#1565C0',
    source: 'registered',
  },
  {
    name: 'fedlora_sec',
    path: '~/projects/fedlora_sec',
    expanded_path: '/home/u/projects/fedlora_sec',
    source: 'discovered',
  },
];

function makeWorkspace(overrides: Partial<Workspace> = {}): Workspace {
  return {
    id: 'ws_fedlora',
    name: 'fedlora',
    color: '#f472b6',
    description: '',
    default_project: '',
    default_cwd: '',
    sort_order: 0,
    members: [],
    created_at: '',
    updated_at: '',
    ...overrides,
  };
}

describe('workspace default directory and bound project configuration', () => {
  let target: HTMLDivElement;
  const mounted: Array<Record<string, unknown>> = [];

  function mountComponent(
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    Component: any,
    props: Record<string, unknown> = {},
  ): Record<string, unknown> {
    const instance = mount(Component, { target, props });
    mounted.push(instance);
    flushSync();
    return instance;
  }

  beforeEach(() => {
    target = document.createElement('div');
    document.body.appendChild(target);
    appStore.authChecking = false;
    appStore.authAuthenticated = true;
    appStore.preferences = { ...DEFAULT_PREFERENCES };
    appStore.profiles = [...DEFAULT_PROFILES];
    appStore.configuredProjects = [...PROJECTS];
    appStore.tree = { roots: [], collapsed: [], unread_count: 0, projects: [], synced_at: '' };
    appStore.workspaces = [];
    appStore.activeWorkspaceId = '';
    appStore.projectFilter = '';
    appStore.workspaceModalOpen = false;
    appStore.editingWorkspaceId = '';
    appStore.workspacePreselectNode = null;
    appStore.deriveModalOpen = false;
    appStore.deriveParentNode = null;
  });

  afterEach(() => {
    while (mounted.length > 0) {
      const comp = mounted.pop();
      try {
        if (comp) unmount(comp);
      } catch {
        // already unmounted
      }
    }
    target.remove();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('WorkspaceModal configures bound project and default cwd via quick chip, clear, and save', async () => {
    const ws = makeWorkspace({ id: 'ws_fedlora', name: 'fedlora' });
    appStore.workspaces = [ws];
    appStore.editingWorkspaceId = 'ws_fedlora';
    appStore.workspaceModalOpen = true;

    const saveSpy = vi
      .spyOn(appStore, 'saveUpdatedWorkspace')
      .mockResolvedValue({ ...ws, default_project: 'fedlora_sec', default_cwd: '~/projects/fedlora_sec' });

    mountComponent(WorkspaceModal);

    const projInput = target.querySelector<HTMLInputElement>('#ws-default-project')!;
    const cwdInput = target.querySelector<HTMLInputElement>('#ws-default-cwd')!;
    expect(projInput.value).toBe('');
    expect(cwdInput.value).toBe('');

    // Click the fedlora_sec quick chip -> populates both bound project and default cwd
    const chips = Array.from(target.querySelectorAll<HTMLButtonElement>('.proj-chip'));
    const fedChip = chips.find((btn) => btn.textContent?.includes('fedlora_sec'))!;
    fedChip.click();
    flushSync();

    expect(projInput.value).toBe('fedlora_sec');
    expect(cwdInput.value).toBe('~/projects/fedlora_sec');

    // Submit saves both fields
    target
      .querySelector<HTMLFormElement>('form.modal-form')!
      .dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();

    await vi.waitFor(() => {
      expect(saveSpy).toHaveBeenCalledTimes(1);
    });
    expect(saveSpy).toHaveBeenCalledWith(
      'ws_fedlora',
      expect.objectContaining({
        name: 'fedlora',
        default_project: 'fedlora_sec',
        default_cwd: '~/projects/fedlora_sec',
      }),
      [],
    );

    // Clear button resets both fields
    const clearBtn = target.querySelector<HTMLButtonElement>('.clear-defaults-btn')!;
    clearBtn.click();
    flushSync();
    expect(projInput.value).toBe('');
    expect(cwdInput.value).toBe('');
  });

  it('WorkspaceModal preserves unsaved default_project and default_cwd across background SSE workspace updates', () => {
    const ws = makeWorkspace({ id: 'ws_fedlora', name: 'fedlora' });
    appStore.workspaces = [ws];
    appStore.editingWorkspaceId = 'ws_fedlora';
    appStore.workspaceModalOpen = true;

    mountComponent(WorkspaceModal);

    const projInput = target.querySelector<HTMLInputElement>('#ws-default-project')!;
    const cwdInput = target.querySelector<HTMLInputElement>('#ws-default-cwd')!;

    cwdInput.value = '~/projects/fedlora_sec/custom';
    cwdInput.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    expect(projInput.value).toBe('fedlora_sec');

    // Background SSE replaces workspace list
    appStore.workspaces = [{ ...ws, description: 'Updated remotely' }];
    flushSync();

    expect(projInput.value).toBe('fedlora_sec');
    expect(cwdInput.value).toBe('~/projects/fedlora_sec/custom');
  });

  it('WorkspaceModal directory browser selects a server directory and infers matching project', async () => {
    appStore.workspaceModalOpen = true;
    appStore.editingWorkspaceId = '';

    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          path: '/home/u/projects',
          display_path: '~/projects',
          parent: '/home/u',
          home: '/home/u',
          exists: true,
          shortcuts: [{ label: '~/projects', path: '/home/u/projects', display_path: '~/projects' }],
          entries: [
            {
              name: 'fedlora_sec',
              path: '/home/u/projects/fedlora_sec',
              display_path: '~/projects/fedlora_sec',
              is_git: true,
              project_name: 'fedlora_sec',
            },
          ],
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal('fetch', fetchMock);

    mountComponent(WorkspaceModal);

    target.querySelector<HTMLButtonElement>('.browse-btn')!.click();
    flushSync();

    await vi.waitFor(() => {
      expect(target.querySelectorAll('.dir-row').length).toBe(1);
    });

    target.querySelector<HTMLDivElement>('.dir-row')!.click();
    flushSync();

    expect(target.querySelector<HTMLInputElement>('#ws-default-cwd')!.value).toBe(
      '~/projects/fedlora_sec',
    );
    expect(target.querySelector<HTMLInputElement>('#ws-default-project')!.value).toBe('fedlora_sec');
  });

  it('DeriveModal prefills cwd and project from active workspace defaults (even when workspace name differs)', () => {
    appStore.workspaces = [
      makeWorkspace({
        id: 'ws_fedlora',
        name: 'fedlora',
        default_project: 'fedlora_sec',
        default_cwd: '~/projects/fedlora_sec',
      }),
    ];
    appStore.activeWorkspaceId = 'ws_fedlora';

    mountComponent(DeriveModal, { parent: null });

    expect(target.querySelector<HTMLInputElement>('#derive-cwd')!.value).toBe(
      '~/projects/fedlora_sec',
    );
    expect(target.querySelector<HTMLInputElement>('#derive-project')!.value).toBe('fedlora_sec');
  });

  it('DeriveModal resolves cwd from bound default_project alone and updates when projects arrive asynchronously', () => {
    appStore.configuredProjects = [];
    appStore.workspaces = [
      makeWorkspace({
        id: 'ws_fedlora',
        name: 'fedlora',
        default_project: 'fedlora_sec',
        default_cwd: '',
      }),
    ];
    appStore.activeWorkspaceId = 'ws_fedlora';

    mountComponent(DeriveModal, { parent: null });

    expect(target.querySelector<HTMLInputElement>('#derive-project')!.value).toBe('fedlora_sec');
    expect(target.querySelector<HTMLInputElement>('#derive-cwd')!.value).toBe('');

    // Simulate refreshProjects() completing after mount
    appStore.configuredProjects = [...PROJECTS];
    flushSync();

    expect(target.querySelector<HTMLInputElement>('#derive-cwd')!.value).toBe(
      '~/projects/fedlora_sec',
    );
  });

  it('DeriveModal does not overwrite manual cwd clear when configuredProjects refreshes', () => {
    appStore.configuredProjects = [];
    appStore.workspaces = [
      makeWorkspace({
        id: 'ws_fedlora',
        name: 'fedlora',
        default_project: 'fedlora_sec',
        default_cwd: '',
      }),
    ];
    appStore.activeWorkspaceId = 'ws_fedlora';

    mountComponent(DeriveModal, { parent: null });

    const cwdInput = target.querySelector<HTMLInputElement>('#derive-cwd')!;
    cwdInput.value = '/tmp/manual';
    cwdInput.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();

    appStore.configuredProjects = [...PROJECTS];
    flushSync();

    expect(cwdInput.value).toBe('/tmp/manual');
  });

  it('buildQuickProjectDeriveValues uses active workspace defaults when no session is selected', () => {
    const ws = makeWorkspace({
      id: 'ws_fedlora',
      name: 'fedlora',
      default_project: 'fedlora_sec',
      default_cwd: '~/projects/fedlora_sec',
    });

    const values = buildQuickProjectDeriveValues(
      null,
      ws,
      '',
      PROJECTS,
      DEFAULT_PREFERENCES,
      DEFAULT_PROFILES,
    );
    expect(values).toEqual(
      expect.objectContaining({
        parent: null,
        project: 'fedlora_sec',
        cwd: '~/projects/fedlora_sec',
        workspaceId: 'ws_fedlora',
      }),
    );

    const unconfiguredWs = makeWorkspace({ id: 'ws_misc', name: '云边' });
    expect(
      buildQuickProjectDeriveValues(
        null,
        unconfiguredWs,
        '',
        PROJECTS,
        DEFAULT_PREFERENCES,
        DEFAULT_PROFILES,
      ),
    ).toBeNull();
  });

  it('TreeSidebar displays configured workspace default badge and opens edit modal on click', () => {
    appStore.workspaces = [
      makeWorkspace({
        id: 'ws_fedlora',
        name: 'fedlora',
        default_project: 'fedlora_sec',
        default_cwd: '~/projects/fedlora_sec',
      }),
    ];
    appStore.activeWorkspaceId = 'ws_fedlora';

    const editSpy = vi.spyOn(appStore, 'openEditWorkspaceModal').mockImplementation(() => {});

    mountComponent(TreeSidebar, {
      width: 280,
      overlay: false,
      collapsed: false,
      onToggleCollapse: () => {},
      onResizeWidth: () => {},
      onResizeEnd: () => {},
      onRequestKill: () => {},
    });

    const badge = target.querySelector<HTMLButtonElement>('[data-testid="ws-defaults-badge"]')!;
    expect(badge).not.toBeNull();
    expect(badge.textContent).toContain('fedlora_sec');
    expect(badge.textContent).toContain('~/projects/fedlora_sec');

    badge.click();
    expect(editSpy).toHaveBeenCalledWith('ws_fedlora');
  });

  for (const [name, openForm, projectId, cwdId] of [
    ['DeriveModal', () => mountComponent(DeriveModal, { parent: null }), '#derive-project', '#derive-cwd'],
    [
      'WorkspaceModal',
      () => {
        appStore.workspaceModalOpen = true;
        mountComponent(WorkspaceModal);
      },
      '#ws-default-project',
      '#ws-default-cwd',
    ],
  ] as const) {
    it(`R4-webui-12: ${name} takes back the directory of a project whose name was only typed through`, () => {
      openForm();
      const projInput = target.querySelector<HTMLInputElement>(projectId)!;
      const cwdInput = target.querySelector<HTMLInputElement>(cwdId)!;
      const enter = (input: HTMLInputElement, value: string) => {
        input.value = value;
        input.dispatchEvent(new Event('input', { bubbles: true }));
        flushSync();
      };
      const typeProject = (text: string) => {
        for (let i = 1; i <= text.length; i += 1) enter(projInput, text.slice(0, i));
      };

      typeProject('agentmux');
      expect(cwdInput.value).toBe('~/projects/agentmux');
      enter(projInput, 'agentmux-docs');
      expect(cwdInput.value).toBe('');
      enter(projInput, 'fedlora_sec');
      expect(cwdInput.value).toBe('~/projects/fedlora_sec');

      // A directory typed by hand stays, even one that equals what was filled in before.
      enter(cwdInput, '~/projects/fedlora_sec/sub');
      enter(cwdInput, '~/projects/fedlora_sec');
      typeProject('agentmux-docs');
      expect(cwdInput.value).toBe('~/projects/fedlora_sec');
      enter(cwdInput, '/srv/docs');
      typeProject('agentmux-docs');
      expect(cwdInput.value).toBe('/srv/docs');
    });

    it(`R4-webui-12: ${name} goes back to a directory chosen before the project name was typed`, () => {
      openForm();
      const projInput = target.querySelector<HTMLInputElement>(projectId)!;
      const cwdInput = target.querySelector<HTMLInputElement>(cwdId)!;
      const chip = Array.from(target.querySelectorAll<HTMLButtonElement>('.proj-chip')).find((btn) =>
        btn.textContent?.includes('fedlora_sec'),
      )!;
      chip.click();
      flushSync();
      for (const value of ['agentmux', 'agentmux-', 'agentmux', 'agentmux-docs']) {
        projInput.value = value;
        projInput.dispatchEvent(new Event('input', { bubbles: true }));
        flushSync();
      }
      expect(cwdInput.value).toBe('~/projects/fedlora_sec');
    });
  }
});
