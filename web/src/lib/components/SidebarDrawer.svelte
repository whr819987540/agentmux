<script lang="ts">
  /**
   * R3-M-12: the narrow layout's session list (rail + sidebar) as a drawer over the terminal.
   * Tapping outside it or Esc closes it; choosing a session closes it (AppStore.selectNode).
   * It opens with focus on its panel (which also puts away a soft keyboard that was open for the
   * terminal); Tab stays inside it; on close focus goes back to the terminal, except on a
   * touch screen, where that would pop the soft keyboard up again.
   */
  import { onDestroy, onMount, type Snippet } from 'svelte';
  import { appStore } from '../stores/app.svelte';
  import { isModalEscapeKey } from '../utils/modalKeys';
  import { focusableIn } from '../utils/modalShell';

  let { onClose, children }: { onClose: () => void; children: Snippet } = $props();

  let panelEl = $state<HTMLElement | null>(null);

  function handleKeyDown(e: KeyboardEvent): void {
    // A dialog opened from the drawer (row menu → rename, …) handles its own keys.
    if (e.defaultPrevented || appStore.hasBlockingModalOpen || !panelEl) return;
    if (e.key === 'Escape') {
      if (!isModalEscapeKey(e)) return;
      e.preventDefault();
      onClose();
      return;
    }
    if (e.key !== 'Tab' || e.altKey || e.ctrlKey || e.metaKey) return;
    const items = focusableIn(panelEl);
    if (items.length === 0) return;
    const first = items[0];
    const last = items[items.length - 1];
    const active = document.activeElement as HTMLElement | null;
    if (!active || !panelEl.contains(active)) {
      e.preventDefault();
      (e.shiftKey ? last : first).focus();
    } else if (e.shiftKey && (active === first || active === panelEl)) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && active === last) {
      e.preventDefault();
      first.focus();
    }
  }

  onMount(() => {
    window.addEventListener('keydown', handleKeyDown);
    panelEl?.focus({ preventScroll: true });
  });

  onDestroy(() => {
    window.removeEventListener('keydown', handleKeyDown);
    if (appStore.touchInput || typeof document === 'undefined') return;
    const active = document.activeElement;
    if (active && active !== document.body && !panelEl?.contains(active)) return;
    document.querySelector<HTMLElement>('.xterm-helper-textarea')?.focus({ preventScroll: true });
  });
</script>

<div class="drawer-layer" data-testid="sidebar-drawer">
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div class="drawer-backdrop" role="presentation" data-testid="sidebar-drawer-backdrop" onclick={onClose}></div>
  <div
    class="drawer-panel"
    bind:this={panelEl}
    role="dialog"
    aria-modal="true"
    aria-label="会话列表"
    tabindex="-1"
  >
    {@render children()}
  </div>
</div>

<style>
  .drawer-layer {
    position: fixed;
    inset: 0;
    z-index: 150;
    display: flex;
  }

  .drawer-backdrop {
    position: absolute;
    inset: 0;
    background: var(--backdrop);
  }

  /*
   * No transform at rest: the tree's ⋯ menu is placed in window coordinates (position: fixed),
   * and a transformed ancestor would become its containing block.
   */
  .drawer-panel {
    position: relative;
    display: flex;
    height: 100%;
    max-width: calc(100% - 44px);
    padding: env(safe-area-inset-top, 0px) 0 env(safe-area-inset-bottom, 0px)
      env(safe-area-inset-left, 0px);
    background: var(--surface-sidebar);
    box-shadow: var(--shadow-modal);
    outline: none;
    animation: drawer-in 0.16s ease-out;
  }

  @keyframes drawer-in {
    from {
      transform: translateX(-24px);
      opacity: 0.4;
    }
    to {
      transform: none;
      opacity: 1;
    }
  }
</style>
