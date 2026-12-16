<script lang="ts">
  // R3-M-06: every binding in one place (they used to be listed only in an empty state that
  // auto-selection almost always hides).
  import Icon from './Icon.svelte';
  import { appStore } from '../stores/app.svelte';
  import {
    SHORTCUT_ACTIONS,
    SHORTCUT_CATEGORIES,
    describeTerminalKeyCapture,
    formatShortcutParts,
  } from '../utils/shortcuts';
  import { modalShell } from '../utils/modalShell';

  /** Keys that are not configurable. */
  const FIXED_KEYS: Array<{ keys: string[]; label: string }> = [
    { keys: ['Ctrl', 'C'], label: '终端里有选中文字时复制，否则发送中断（SIGINT）' },
    { keys: ['Ctrl', 'V'], label: '在终端里粘贴（含图片 / 文件）' },
    { keys: ['Shift', 'Enter'], label: '在终端里换行而不提交' },
    { keys: ['鼠标后退 / 前进'], label: '按访问历史返回上一个 / 前进到下一个终端' },
    { keys: ['Esc'], label: '关闭对话框或菜单' },
    // R3-L-14: the session tree is one Tab stop.
    { keys: ['↑ / ↓'], label: '在会话树中移动（焦点在树上时）' },
    { keys: ['← / →'], label: '折叠 / 展开，或回到上级 / 进入子会话' },
    { keys: ['Enter'], label: '打开焦点所在的会话' },
    { keys: ['Shift', 'F10'], label: '打开会话的操作菜单（也可用菜单键）' },
  ];

  function close(): void {
    appStore.closeShortcutsHelp();
  }

  function editInSettings(): void {
    appStore.closeShortcutsHelp();
    appStore.openSettings('shortcuts');
  }
</script>

<div class="modal-backdrop" role="presentation" use:modalShell={{ onClose: close }}>
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div
    class="modal-card"
    onclick={(e) => e.stopPropagation()}
    role="dialog"
    aria-modal="true"
    aria-labelledby="shortcuts-modal-title"
    tabindex="-1"
    data-testid="shortcuts-modal"
  >
    <div class="modal-header">
      <h3 id="shortcuts-modal-title">
        <Icon name="keyboard" size={15} />
        <span>快捷键</span>
      </h3>
      <button type="button" class="close-btn" aria-label="关闭" onclick={close}>
        <Icon name="x" size={16} />
      </button>
    </div>

    <div class="sheet">
      {#each SHORTCUT_CATEGORIES as category (category.id)}
        <section>
          <h4>{category.label}</h4>
          <ul>
            {#each SHORTCUT_ACTIONS.filter((a) => a.category === category.id) as action (action.id)}
              {@const binding = appStore.shortcuts[action.id] ?? ''}
              {@const parts = formatShortcutParts(binding)}
              {@const capture = describeTerminalKeyCapture(binding)}
              <li>
                <span class="label">{action.label}</span>
                <span class="keys">
                  {#if parts.length > 0}
                    {#each parts as part, i (`${part}-${i}`)}
                      {#if i > 0}<span class="plus">+</span>{/if}
                      <kbd>{part}</kbd>
                    {/each}
                  {:else}
                    <span class="unbound">未绑定</span>
                  {/if}
                  {#if capture}
                    <span class="capture" title={capture}>截走终端按键</span>
                  {/if}
                </span>
              </li>
            {/each}
          </ul>
        </section>
      {/each}

      <section>
        <h4>固定按键</h4>
        <ul>
          {#each FIXED_KEYS as item (item.label)}
            <li>
              <span class="label">{item.label}</span>
              <span class="keys">
                {#each item.keys as part, i (`${part}-${i}`)}
                  {#if i > 0}<span class="plus">+</span>{/if}
                  <kbd>{part}</kbd>
                {/each}
              </span>
            </li>
          {/each}
        </ul>
      </section>
    </div>

    <div class="modal-footer">
      <span class="hint">快捷键在终端之前处理：被占用的组合键不会再发给终端。</span>
      <button type="button" class="btn primary" onclick={editInSettings}>在设置中修改</button>
    </div>
  </div>
</div>

<style>
  .modal-backdrop {
    position: fixed;
    inset: 0;
    z-index: 215;
    background: var(--backdrop);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
  }

  .modal-card {
    width: 100%;
    max-width: 520px;
    max-height: calc(100vh - 32px);
    max-height: calc(100dvh - 32px); /* R3-M-12: what a phone shows (vh includes its hidden toolbars) */
    display: flex;
    flex-direction: column;
    gap: 12px;
    background: var(--surface-panel);
    border-radius: var(--radius-lg);
    padding: 20px 22px;
    box-shadow: var(--shadow-modal);
  }

  .modal-card:focus {
    outline: none;
  }

  .modal-header {
    display: flex;
    justify-content: space-between;
    align-items: center;
  }

  .modal-header h3 {
    margin: 0;
    display: inline-flex;
    align-items: center;
    gap: 8px;
    font-size: 15.5px;
    font-weight: 600;
    color: var(--ink-primary);
  }

  .close-btn {
    border: none;
    background: transparent;
    color: var(--ink-muted);
    width: 28px;
    height: 28px;
    border-radius: 6px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
  }

  .close-btn:hover {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .sheet {
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  h4 {
    margin: 0 0 4px;
    font-size: 11.5px;
    font-weight: 600;
    color: var(--ink-muted);
  }

  ul {
    list-style: none;
    margin: 0;
    padding: 0;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-sm);
    background: var(--surface-inset);
  }

  li {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 6px 10px;
    font-size: 12.5px;
    color: var(--ink-primary);
  }

  li + li {
    border-top: 1px solid var(--border-hairline);
  }

  .keys {
    display: inline-flex;
    align-items: center;
    gap: 3px;
    flex-shrink: 0;
  }

  kbd {
    font-family: var(--font-mono, ui-monospace, monospace);
    font-size: 11px;
    padding: 1px 6px;
    border-radius: 4px;
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
    color: var(--ink-primary);
  }

  .plus {
    font-size: 10px;
    color: var(--ink-muted);
  }

  .unbound {
    font-size: 11.5px;
    color: var(--ink-muted);
  }

  .capture {
    margin-left: 6px;
    font-size: 10px;
    font-weight: 600;
    padding: 1px 6px;
    border-radius: 999px;
    color: var(--signal-waiting);
    background: var(--signal-waiting-bg);
    border: 1px solid var(--signal-waiting-border);
    cursor: help;
  }

  .modal-footer {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding-top: 8px;
    border-top: 1px solid var(--border-hairline);
  }

  .hint {
    font-size: 11.5px;
    color: var(--ink-muted);
  }

  .btn {
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
    color: var(--ink-primary);
    border-radius: var(--radius-sm);
    padding: 7px 14px;
    font-size: 12.5px;
    font-weight: 500;
    cursor: pointer;
    flex-shrink: 0;
  }

  .btn.primary {
    background: var(--accent);
    border-color: var(--accent);
    color: var(--accent-ink);
    font-weight: 600;
  }
</style>
