<script lang="ts">
  import { onDestroy } from 'svelte';
  import Icon from './Icon.svelte';
  import { copyTextToClipboard, type MdCodeVariant } from '../utils/transcriptMarkdown';

  let {
    text,
    lang = '',
    variant = undefined,
  }: {
    text: string;
    lang?: string;
    variant?: MdCodeVariant;
  } = $props();

  let collapsed = $state(false);
  let copied = $state(false);
  let copyTimer: ReturnType<typeof setTimeout> | undefined;

  const displayLang = $derived.by(() => {
    if (lang) return lang;
    if (variant === 'bash-stdout') return 'stdout';
    if (variant === 'bash-stderr') return 'stderr';
    return '代码';
  });

  const previewLine = $derived.by(() => {
    const first = text
      .split(/\r?\n/)
      .map((line) => line.trim())
      .find((line) => line.length > 0);
    return first ? first.slice(0, 140) : '';
  });

  async function handleCopy(): Promise<void> {
    const ok = await copyTextToClipboard(text);
    if (!ok) return;
    if (copyTimer !== undefined) clearTimeout(copyTimer);
    copied = true;
    copyTimer = setTimeout(() => {
      copied = false;
      copyTimer = undefined;
    }, 1500);
  }

  onDestroy(() => {
    if (copyTimer !== undefined) clearTimeout(copyTimer);
  });
</script>

<div
  class="code-block"
  class:stderr={variant === 'bash-stderr'}
  data-code-block
  data-language={lang}
>
  <div class="code-header">
    <button
      type="button"
      class="code-toggle"
      aria-expanded={!collapsed}
      title={collapsed ? '展开代码块' : '折叠代码块'}
      onclick={() => (collapsed = !collapsed)}
    >
      <span class="code-chevron" class:open={!collapsed}>
        <Icon name="chevron-right" size={11} strokeWidth={2.2} />
      </span>
      <span class="code-lang">{displayLang}</span>
      {#if collapsed && previewLine}
        <span class="code-preview">{previewLine}</span>
      {/if}
    </button>
    <button
      type="button"
      class="code-copy"
      class:copied
      title={copied ? '已复制' : '复制代码'}
      aria-label={copied ? '已复制代码' : '复制代码'}
      onclick={() => void handleCopy()}
    >
      <Icon name={copied ? 'check' : 'copy'} size={12} />
      <span>{copied ? '已复制' : '复制'}</span>
    </button>
  </div>
  {#if !collapsed}
    <pre class="msg-code" data-lang={lang || undefined}><code>{text}</code></pre>
  {/if}
</div>

<style>
  .code-block {
    background: var(--av-code-bg);
    border: 1px solid var(--av-code-border);
    border-radius: var(--radius-md);
    margin: 6px 0;
    overflow: hidden;
  }

  .code-block.stderr {
    border-color: color-mix(in srgb, var(--signal-danger) 42%, var(--av-code-border));
  }

  .code-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 4px 8px 4px 10px;
    border-bottom: 1px solid color-mix(in srgb, var(--av-code-text) 10%, transparent);
    background: color-mix(in srgb, var(--av-code-text) 4%, var(--av-code-bg));
  }

  .code-toggle {
    flex: 1;
    min-width: 0;
    display: flex;
    align-items: center;
    gap: 6px;
    border: none;
    background: transparent;
    padding: 2px 0;
    text-align: left;
    color: var(--av-code-text);
    cursor: pointer;
  }

  .code-chevron {
    display: inline-flex;
    align-items: center;
    opacity: 0.55;
    transition: transform 0.14s ease;
    flex-shrink: 0;
  }

  .code-chevron.open {
    transform: rotate(90deg);
  }

  .code-lang {
    font-family: var(--font-mono);
    font-size: 11px;
    font-weight: 500;
    opacity: 0.72;
    flex-shrink: 0;
  }

  .code-preview {
    font-family: var(--font-mono);
    font-size: 11px;
    opacity: 0.48;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    min-width: 0;
  }

  .code-copy {
    flex-shrink: 0;
    display: inline-flex;
    align-items: center;
    gap: 4px;
    border: 1px solid color-mix(in srgb, var(--av-code-text) 16%, transparent);
    background: transparent;
    color: color-mix(in srgb, var(--av-code-text) 78%, transparent);
    border-radius: 4px;
    padding: 2px 7px;
    font-size: 11px;
    line-height: 1.4;
    cursor: pointer;
    transition: background 0.12s ease, color 0.12s ease, border-color 0.12s ease;
  }

  .code-copy:hover {
    background: color-mix(in srgb, var(--av-code-text) 10%, transparent);
    color: var(--av-code-text);
  }

  .code-copy.copied {
    color: var(--signal-done);
    border-color: color-mix(in srgb, var(--signal-done) 45%, transparent);
  }

  .msg-code {
    margin: 0;
    padding: 10px 14px;
    font-family: var(--font-mono);
    font-size: 12.5px;
    line-height: 1.55;
    color: var(--av-code-text);
    white-space: pre;
    overflow-x: auto;
    max-height: 440px;
    overflow-y: auto;
  }

  .msg-code code {
    font-family: inherit;
    font-size: inherit;
    background: none;
    border: none;
    padding: 0;
    color: inherit;
  }
</style>
