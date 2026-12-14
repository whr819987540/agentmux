<script lang="ts">
  // R3-L-21: a code-split chunk failed to load: typically the server was updated while this
  // page stayed open, so the chunk names it knows no longer exist. A reload fixes it.
  let { what, inline = false }: { what: string; inline?: boolean } = $props();
</script>

<div class="lazy-load-error" class:inline role="alert">
  <span>{what}加载失败，服务可能已更新或暂时不可达。</span>
  <button type="button" onclick={() => window.location.reload()}>刷新页面</button>
</div>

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
