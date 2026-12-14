<script lang="ts">
  import { reloadOnceAfterChunkError } from '../lazyComponents';

  // R3-L-21: a code-split chunk failed to load: typically the server was updated while this
  // page stayed open, so the chunk names it knows no longer exist. A reload fixes it.
  // R3-L-27: the page reloads by itself, once; only a failure after that shows the prompt.
  let {
    what,
    inline = false,
    reload = () => window.location.reload(),
  }: { what: string; inline?: boolean; reload?: () => void } = $props();

  let phase = $state<'checking' | 'reloading' | 'failed'>('checking');
  // svelte-ignore state_referenced_locally
  void reloadOnceAfterChunkError(reload).then((reloading) => {
    phase = reloading ? 'reloading' : 'failed';
  });
</script>

{#if phase === 'checking'}
  <div class="lazy-load-error" class:inline role="status">
    <span>{what}加载失败，正在检查服务…</span>
  </div>
{:else if phase === 'reloading'}
  <div class="lazy-load-error" class:inline role="status">
    <span>服务已更新，正在刷新页面…</span>
  </div>
{:else}
  <div class="lazy-load-error" class:inline role="alert">
    <span>{what}加载失败，服务可能已更新或暂时不可达。</span>
    <button type="button" onclick={() => reload()}>刷新页面</button>
  </div>
{/if}

<style>
  .lazy-load-error {
    position: fixed;
    left: 50%;
    bottom: 24px;
    transform: translateX(-50%);
    z-index: 300;
    display: flex;
    align-items: center;
    gap: 12px;
    padding: 10px 14px;
    border-radius: var(--radius-md);
    border: 1px solid var(--signal-danger);
    background: var(--surface-panel);
    color: var(--ink-primary);
    font-size: 13px;
    box-shadow: var(--shadow-modal);
  }

  .lazy-load-error.inline {
    position: static;
    transform: none;
    margin: 24px auto;
    width: fit-content;
  }

  button {
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    border-radius: var(--radius-sm);
    padding: 4px 10px;
    cursor: pointer;
  }
</style>
