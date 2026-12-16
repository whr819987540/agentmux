<script lang="ts">
  import { onDestroy, tick, untrack } from 'svelte';
  import Icon from './Icon.svelte';
  import TranscriptCodeBlock from './TranscriptCodeBlock.svelte';
  import TranscriptMarkdown from './TranscriptMarkdown.svelte';
  import { ApiError, fetchTranscript } from '../api';
  import { appStore } from '../stores/app.svelte';
  import type { TranscriptMessage } from '../types';
  import { copyTextToClipboard } from '../utils/transcriptMarkdown';
  import {
    TRANSCRIPT_ZOOM_DEFAULT,
    TRANSCRIPT_ZOOM_MAX,
    TRANSCRIPT_ZOOM_MIN,
    clampTranscriptZoom,
    createWheelZoomAccumulator,
    isZoomResetKeyEvent,
    isZoomWheelEvent,
    loadTranscriptZoom,
    saveTranscriptZoom,
    stepTranscriptZoom,
  } from '../utils/transcriptZoom';
  import {
    activitySummary,
    activityToolNames,
    buildTranscriptItems,
    formatTranscriptTime,
    messageCopyText,
    toolCategory,
    transcriptRoleBadge,
    transcriptRoleLabel,
    type MessageItem,
  } from '../utils/transcriptView';

  /**
   * Read-only transcript of a session whose tmux terminal is gone (a ghost node), read from
   * AgentsView through AgentMux. Newest page first; older pages load when scrolled to the top.
   * Markdown is rendered strictly from a typed AST (never `{@html}`), matching AgentsView's format.
   */
  let {
    avSessionId,
    agentType = '',
    profileId = '',
  }: { avSessionId: string; agentType?: string; profileId?: string } = $props();

  const PAGE_SIZE = 40;
  /** Load older messages once the view is scrolled this close to the top. */
  const LOAD_OLDER_THRESHOLD_PX = 160;

  let messages = $state<TranscriptMessage[]>([]);
  let status = $state<'loading' | 'ready' | 'error'>('loading');
  let errorText = $state('');
  let hasMore = $state(false);
  let nextBefore = $state(0);
  let loadingOlder = $state(false);
  let olderError = $state('');
  let shell = $state<HTMLDivElement | undefined>();
  let scroller = $state<HTMLDivElement | undefined>();
  /** Zoom percentage (60–200) applied only to the rendered transcript log. */
  let zoomPercent = $state<number>(loadTranscriptZoom());
  let showZoomToast = $state(false);
  let zoomToastTimer: ReturnType<typeof setTimeout> | undefined;
  const wheelZoomAcc = createWheelZoomAccumulator();
  /** Key of the message or tool entry whose copy button recently succeeded. */
  let copiedKey = $state<string | null>(null);
  let copiedTimer: ReturnType<typeof setTimeout> | undefined;
  /** Bumped per session so a late answer for the previous session is dropped. */
  let generation = 0;

  const items = $derived(buildTranscriptItems(messages));

  function describeError(err: unknown): string {
    if (err instanceof ApiError) {
      if (err.status === 404) return 'AgentsView 中没有找到这个会话（可能尚未入库或已被删除）';
      if (err.status === 502 || err.status === 503) return `AgentsView 暂不可用：${err.message}`;
      return err.message || `HTTP ${err.status}`;
    }
    return err instanceof Error ? err.message : String(err);
  }

  async function copyWithFeedback(key: string, text: string): Promise<void> {
    if (!text) return;
    const ok = await copyTextToClipboard(text);
    if (!ok) return;
    if (copiedTimer !== undefined) clearTimeout(copiedTimer);
    copiedKey = key;
    copiedTimer = setTimeout(() => {
      copiedKey = null;
      copiedTimer = undefined;
    }, 1500);
  }

  async function copyMessage(item: MessageItem): Promise<void> {
    await copyWithFeedback(item.key, messageCopyText(item));
  }

  async function loadNewest(id: string): Promise<void> {
    const gen = ++generation;
    status = 'loading';
    errorText = '';
    olderError = '';
    messages = [];
    hasMore = false;
    loadingOlder = false;
    try {
      const page = await fetchTranscript(id, undefined, PAGE_SIZE);
      if (gen !== generation) return;
      messages = page.messages ?? [];
      hasMore = page.has_more;
      nextBefore = page.next_before;
      status = 'ready';
      await tick();
      if (gen === generation && scroller) scroller.scrollTop = scroller.scrollHeight;
    } catch (err) {
      if (gen !== generation) return;
      status = 'error';
      errorText = describeError(err);
    }
  }

  async function loadOlder(): Promise<void> {
    if (!hasMore || loadingOlder || status !== 'ready') return;
    const gen = generation;
    loadingOlder = true;
    olderError = '';
    try {
      const page = await fetchTranscript(avSessionId, nextBefore, PAGE_SIZE);
      if (gen !== generation) return;
      const prevHeight = scroller?.scrollHeight ?? 0;
      const prevTop = scroller?.scrollTop ?? 0;
      messages = [...(page.messages ?? []), ...messages];
      hasMore = page.has_more;
      nextBefore = page.next_before;
      await tick();
      // Keep the message the user was reading where it was.
      if (gen === generation && scroller) {
        scroller.scrollTop = prevTop + (scroller.scrollHeight - prevHeight);
      }
    } catch (err) {
      if (gen === generation) olderError = describeError(err);
    } finally {
      if (gen === generation) loadingOlder = false;
    }
  }

  function flashZoomPill(): void {
    showZoomToast = true;
    if (zoomToastTimer !== undefined) clearTimeout(zoomToastTimer);
    zoomToastTimer = setTimeout(() => {
      showZoomToast = false;
      zoomToastTimer = undefined;
    }, 1400);
  }

  async function applyZoom(next: number): Promise<void> {
    const clamped = clampTranscriptZoom(next);
    if (clamped === zoomPercent) {
      flashZoomPill();
      return;
    }
    const el = scroller;
    const wasNearBottom =
      el != null &&
      el.scrollHeight > el.clientHeight &&
      el.scrollHeight - el.scrollTop - el.clientHeight < 24;
    const centerRatio =
      el && el.scrollHeight > el.clientHeight
        ? (el.scrollTop + el.clientHeight / 2) / el.scrollHeight
        : null;

    zoomPercent = clamped;
    saveTranscriptZoom(clamped);
    flashZoomPill();

    if (el) {
      await tick();
      if (wasNearBottom) {
        el.scrollTop = el.scrollHeight;
      } else if (centerRatio !== null && el.scrollHeight > el.clientHeight) {
        el.scrollTop = Math.max(0, centerRatio * el.scrollHeight - el.clientHeight / 2);
      }
    }
  }

  function onScroll(): void {
    if (scroller && scroller.scrollTop < LOAD_OLDER_THRESHOLD_PX && !olderError) {
      void loadOlder();
    }
  }

  $effect(() => {
    const el = shell;
    if (!el) return;
    const onWheel = (ev: WheelEvent): void => {
      if (!isZoomWheelEvent(ev)) return;
      ev.preventDefault();
      ev.stopPropagation();
      const step = wheelZoomAcc.consume(ev.deltaY, ev.timeStamp || Date.now());
      if (step !== 0) {
        void applyZoom(stepTranscriptZoom(zoomPercent, step));
      }
    };
    el.addEventListener('wheel', onWheel, { passive: false });
    return () => {
      el.removeEventListener('wheel', onWheel);
      wheelZoomAcc.reset();
    };
  });

  $effect(() => {
    if (typeof window === 'undefined') return;
    const onKeyDown = (ev: KeyboardEvent): void => {
      if (!isZoomResetKeyEvent(ev)) return;
      if (appStore.hasBlockingModalOpen) return;
      const target = ev.target as HTMLElement | null;
      if (
        target &&
        (target.tagName === 'INPUT' ||
          target.tagName === 'TEXTAREA' ||
          target.tagName === 'SELECT' ||
          target.isContentEditable)
      ) {
        return;
      }
      ev.preventDefault();
      void applyZoom(TRANSCRIPT_ZOOM_DEFAULT);
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  });

  $effect(() => {
    const id = avSessionId;
    untrack(() => {
      if (id) {
        void loadNewest(id);
      } else {
        generation += 1;
        status = 'error';
        errorText = '这个节点没有 AgentsView 会话 ID，无法读取会话记录';
      }
    });
  });

  onDestroy(() => {
    if (copiedTimer !== undefined) clearTimeout(copiedTimer);
    if (zoomToastTimer !== undefined) clearTimeout(zoomToastTimer);
  });

  const assistantLabel = $derived(transcriptRoleLabel('assistant', agentType, profileId));
  const roleLabel = (role: string): string =>
    role === 'assistant' ? assistantLabel : transcriptRoleLabel(role, agentType, profileId);
</script>

<div class="transcript-shell" bind:this={shell}>
  {#if zoomPercent !== TRANSCRIPT_ZOOM_DEFAULT || showZoomToast}
    <div
      class="zoom-pill"
      role="group"
      aria-label="会话内容缩放"
      data-testid="transcript-zoom-pill"
    >
      <button
        type="button"
        class="zoom-step"
        title="缩小会话内容 (Ctrl+滚轮下)"
        aria-label="缩小会话内容"
        disabled={zoomPercent <= TRANSCRIPT_ZOOM_MIN}
        onclick={() => void applyZoom(stepTranscriptZoom(zoomPercent, -1))}
      >
        −
      </button>
      <button
        type="button"
        class="zoom-value"
        title="点击重置为 100% (Ctrl+0)"
        aria-label={`当前缩放 ${zoomPercent}%，点击重置为 100%`}
        onclick={() => void applyZoom(TRANSCRIPT_ZOOM_DEFAULT)}
      >
        {zoomPercent}%
      </button>
      <button
        type="button"
        class="zoom-step"
        title="放大会话内容 (Ctrl+滚轮上)"
        aria-label="放大会话内容"
        disabled={zoomPercent >= TRANSCRIPT_ZOOM_MAX}
        onclick={() => void applyZoom(stepTranscriptZoom(zoomPercent, 1))}
      >
        +
      </button>
    </div>
  {/if}

  <div
    class="transcript"
    bind:this={scroller}
    onscroll={onScroll}
    data-testid="ghost-transcript"
    aria-busy={status === 'loading' || loadingOlder}
  >
    {#if status === 'loading'}
      <div class="state">正在读取会话记录…</div>
    {:else if status === 'error'}
      <div class="state error">
        <p>{errorText}</p>
        {#if avSessionId}
          <button type="button" class="link-btn" onclick={() => void loadNewest(avSessionId)}>
            <Icon name="refresh" size={13} />
            <span>重试</span>
          </button>
        {/if}
      </div>
    {:else}
      <div
        class="log"
        data-zoom={zoomPercent}
        style:--transcript-zoom={zoomPercent !== TRANSCRIPT_ZOOM_DEFAULT
          ? String(zoomPercent / 100)
          : undefined}
      >
      <div class="edge">
        {#if hasMore}
          <button
            type="button"
            class="link-btn"
            disabled={loadingOlder}
            onclick={() => {
              olderError = '';
              void loadOlder();
            }}
          >
            {loadingOlder ? '正在加载更早的消息…' : '加载更早的消息'}
          </button>
          {#if olderError}
            <span class="older-error">{olderError}</span>
          {/if}
        {:else if items.length > 0}
          <span class="edge-mark">会话开始</span>
        {/if}
      </div>

      {#if items.length === 0}
        <div class="state">这个会话没有可显示的消息</div>
      {/if}

      {#each items as item (item.key)}
        {#if item.type === 'message'}
          {@const copyable = messageCopyText(item)}
          <article
            class="msg"
            class:user={item.role === 'user'}
            class:assistant={item.role !== 'user'}
            class:continued={item.continued}
            title={item.continued ? formatTranscriptTime(item.timestamp) : undefined}
          >
            {#if !item.continued}
              <header class="msg-head">
                <span class="role-icon" class:user={item.role === 'user'} aria-hidden="true">
                  {transcriptRoleBadge(item.role)}
                </span>
                <span class="who">{roleLabel(item.role)}</span>
                {#if item.timestamp}
                  <time datetime={item.timestamp}>{formatTranscriptTime(item.timestamp)}</time>
                {/if}
                {#if copyable}
                  <button
                    type="button"
                    class="msg-copy"
                    class:copied={copiedKey === item.key}
                    title={copiedKey === item.key ? '已复制' : '复制消息'}
                    aria-label={copiedKey === item.key ? '已复制消息' : '复制消息'}
                    onclick={() => void copyMessage(item)}
                  >
                    <Icon name={copiedKey === item.key ? 'check' : 'copy'} size={12} />
                  </button>
                {/if}
              </header>
            {/if}
            <div class="msg-body">
              {#each item.parts as part, i (i)}
                {#if part.type === 'text'}
                  <div class="msg-text">
                    <TranscriptMarkdown text={part.text} />
                  </div>
                {:else if part.type === 'code'}
                  <TranscriptCodeBlock text={part.text} lang={part.lang} />
                {:else}
                  <details class="thinking">
                    <summary>
                      <span class="fold-chevron" aria-hidden="true">
                        <Icon name="chevron-right" size={11} strokeWidth={2.2} />
                      </span>
                      <span class="thinking-label">思考过程</span>
                    </summary>
                    <div class="thinking-text">{part.text}</div>
                  </details>
                {/if}
              {/each}
            </div>
            {#if item.truncated}
              <p class="cut">内容过长，这里只显示前一部分；完整内容请在 AgentsView 中查看。</p>
            {/if}
          </article>
        {:else}
          <details class="activity">
            <summary>
              <span class="fold-chevron" aria-hidden="true">
                <Icon name="chevron-right" size={11} strokeWidth={2.2} />
              </span>
              <Icon name="terminal" size={12} />
              <span class="activity-count">{activitySummary(item)}</span>
              {#if item.toolCount > 0}
                <span class="activity-tools">{activityToolNames(item).join(' · ')}</span>
              {/if}
            </summary>
            <ol class="activity-list">
              {#each item.entries as entry (entry.key)}
                <li class="entry">
                  {#if entry.type === 'tool'}
                    {@const cat = toolCategory(entry.tool)}
                    <div class="entry-head">
                      <span class="entry-name cat-{cat}">{entry.tool || 'Tool'}</span>
                      {#if entry.label}
                        <span class="entry-label">{entry.label}</span>
                      {/if}
                      {#if entry.text}
                        <button
                          type="button"
                          class="entry-copy"
                          class:copied={copiedKey === entry.key}
                          title={copiedKey === entry.key ? '已复制' : '复制工具内容'}
                          aria-label={copiedKey === entry.key ? '已复制工具内容' : '复制工具内容'}
                          onclick={() => void copyWithFeedback(entry.key, entry.text)}
                        >
                          <Icon name={copiedKey === entry.key ? 'check' : 'copy'} size={11} />
                        </button>
                      {/if}
                    </div>
                    {#if entry.text}
                      <pre class="entry-body">{entry.text}</pre>
                    {/if}
                  {:else}
                    <div class="entry-thinking-card">
                      <div class="entry-head">
                        <span class="entry-name thinking-name">思考</span>
                      </div>
                      <div class="entry-thinking">{entry.text}</div>
                    </div>
                  {/if}
                  {#if entry.truncated}
                    <span class="cut">（已截断）</span>
                  {/if}
                </li>
              {/each}
            </ol>
          </details>
        {/if}
      {/each}
    </div>
  {/if}
  </div>
</div>

<style>
  .transcript-shell {
    position: relative;
    flex: 1;
    min-height: 0;
    display: flex;
    flex-direction: column;
  }

  .zoom-pill {
    position: absolute;
    top: 10px;
    right: 16px;
    z-index: 4;
    display: inline-flex;
    align-items: center;
    gap: 2px;
    padding: 2px 4px;
    border-radius: 999px;
    border: 1px solid var(--border-strong);
    background: color-mix(in srgb, var(--surface-elevated) 92%, transparent);
    box-shadow: var(--shadow-popover);
    font-size: 11.5px;
    color: var(--ink-primary);
  }

  .zoom-step,
  .zoom-value {
    border: none;
    background: transparent;
    color: inherit;
    cursor: pointer;
    border-radius: 999px;
    line-height: 1;
    padding: 4px 6px;
    font-family: var(--font-mono);
    font-size: 11.5px;
  }

  .zoom-step {
    font-weight: 600;
    min-width: 22px;
  }

  .zoom-value {
    min-width: 44px;
    text-align: center;
    font-variant-numeric: tabular-nums;
  }

  .zoom-step:hover:not(:disabled),
  .zoom-value:hover {
    background: var(--surface-hover);
  }

  .zoom-step:disabled {
    opacity: 0.35;
    cursor: default;
  }

  .transcript {
    flex: 1;
    min-height: 0;
    overflow-y: auto;
    overscroll-behavior: contain;
    background: var(--surface-canvas);
  }

  .log {
    zoom: var(--transcript-zoom, 1);
    max-width: 900px;
    margin: 0 auto;
    padding: 12px 20px 28px;
    display: flex;
    flex-direction: column;
    gap: 10px;
  }

  .state {
    padding: 28px 20px;
    text-align: center;
    font-size: 13px;
    color: var(--ink-muted);
  }

  .state.error {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 10px;
    color: var(--signal-danger);
  }

  .state p {
    margin: 0;
  }

  .edge {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 6px;
    min-height: 24px;
    padding: 4px 0 6px;
  }

  .edge-mark {
    font-size: 11.5px;
    color: var(--ink-muted);
  }

  .older-error {
    font-size: 12px;
    color: var(--signal-danger);
  }

  .link-btn {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
    color: var(--ink-primary);
    border-radius: var(--radius-sm);
    padding: 5px 12px;
    font-size: 12.5px;
    cursor: pointer;
  }

  .link-btn:disabled {
    opacity: 0.6;
    cursor: default;
  }

  .msg {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding: 12px 16px;
    border-radius: 0 var(--radius-md) var(--radius-md) 0;
    border: 1px solid var(--border-hairline);
    border-left: 4px solid var(--av-assistant-rail);
    background: var(--av-assistant-bg);
    min-width: 0;
  }

  .msg.user {
    background: var(--av-user-bg);
    border-left-color: var(--av-user-rail);
  }

  .msg.continued {
    margin-top: -4px;
  }

  .msg-head {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
  }

  .role-icon {
    width: 20px;
    height: 20px;
    border-radius: 50%;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    font-size: 10.5px;
    font-weight: 700;
    line-height: 1;
    color: #ffffff;
    background: var(--av-assistant-badge);
    flex-shrink: 0;
  }

  .role-icon.user {
    background: var(--av-user-badge);
  }

  .who {
    font-size: 13px;
    font-weight: 600;
    color: var(--ink-primary);
    letter-spacing: 0.01em;
  }

  .msg-head time {
    font-size: 11.5px;
    color: var(--ink-muted);
  }

  .msg-copy {
    margin-left: auto;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 24px;
    height: 24px;
    border: 1px solid transparent;
    border-radius: 5px;
    background: transparent;
    color: var(--ink-muted);
    cursor: pointer;
    opacity: 0;
    transition: opacity 0.14s ease, background 0.12s ease, color 0.12s ease;
  }

  .msg:hover .msg-copy,
  .msg-copy:focus-visible,
  .msg-copy.copied {
    opacity: 1;
  }

  @media (hover: none) {
    .msg-copy {
      opacity: 0.72;
    }
  }

  .msg-copy:hover {
    background: var(--surface-hover);
    border-color: var(--border-hairline);
    color: var(--ink-primary);
  }

  .msg-copy.copied {
    color: var(--signal-done);
  }

  .msg-body {
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-width: 0;
  }

  .msg-text {
    min-width: 0;
  }

  .fold-chevron {
    display: inline-flex;
    align-items: center;
    color: var(--ink-muted);
    transition: transform 0.14s ease;
    flex-shrink: 0;
  }

  details[open] > summary .fold-chevron {
    transform: rotate(90deg);
  }

  .thinking {
    border-left: 2px solid var(--av-thinking-accent);
    background: var(--av-thinking-bg);
    border-radius: 0 var(--radius-sm) var(--radius-sm) 0;
    overflow: hidden;
  }

  .thinking summary {
    display: flex;
    align-items: center;
    gap: 6px;
    padding: 6px 10px;
    cursor: pointer;
    font-size: 12px;
    font-weight: 600;
    color: var(--av-thinking-accent);
    user-select: none;
    list-style: none;
  }

  .thinking summary::-webkit-details-marker {
    display: none;
  }

  .thinking summary:hover {
    background: var(--surface-hover);
  }

  .thinking-label {
    letter-spacing: 0.01em;
  }

  .thinking-text {
    padding: 2px 12px 10px 14px;
    font-size: 12.5px;
    line-height: 1.6;
    color: var(--ink-secondary);
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }

  .cut {
    margin: 0;
    font-size: 11.5px;
    color: var(--ink-muted);
  }

  .activity {
    border: 1px solid var(--av-tool-border);
    border-left: 3px solid var(--av-tool-accent);
    border-radius: 0 var(--radius-md) var(--radius-md) 0;
    padding: 6px 12px;
    background: var(--av-tool-bg);
  }

  .activity summary {
    display: flex;
    align-items: center;
    gap: 6px;
    min-height: 22px;
    list-style: none;
    cursor: pointer;
    font-size: 12px;
    color: var(--ink-muted);
    user-select: none;
  }

  .activity summary::-webkit-details-marker {
    display: none;
  }

  .activity-count {
    color: var(--ink-primary);
    font-weight: 500;
    flex-shrink: 0;
  }

  .activity-tools {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    min-width: 0;
    font-family: var(--font-mono);
    font-size: 11.5px;
    color: var(--ink-muted);
  }

  .activity-list {
    list-style: none;
    margin: 8px 0 2px;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .entry {
    display: flex;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
  }

  .entry-head {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
  }

  .entry-name {
    flex-shrink: 0;
    font-family: var(--font-mono);
    font-size: 11px;
    font-weight: 600;
    color: var(--ink-secondary);
    background: var(--surface-chip);
    border-radius: 4px;
    padding: 1px 6px;
    border: 1px solid var(--border-hairline);
  }

  .entry-name.cat-read {
    color: var(--av-cat-read);
    border-color: color-mix(in srgb, var(--av-cat-read) 32%, transparent);
    background: color-mix(in srgb, var(--av-cat-read) 10%, transparent);
  }

  .entry-name.cat-edit {
    color: var(--av-cat-edit);
    border-color: color-mix(in srgb, var(--av-cat-edit) 32%, transparent);
    background: color-mix(in srgb, var(--av-cat-edit) 10%, transparent);
  }

  .entry-name.cat-bash {
    color: var(--av-cat-bash);
    border-color: color-mix(in srgb, var(--av-cat-bash) 34%, transparent);
    background: color-mix(in srgb, var(--av-cat-bash) 11%, transparent);
  }

  .entry-name.cat-task {
    color: var(--av-cat-task);
    border-color: color-mix(in srgb, var(--av-cat-task) 32%, transparent);
    background: color-mix(in srgb, var(--av-cat-task) 10%, transparent);
  }

  .entry-name.cat-tool {
    color: var(--av-cat-tool);
    border-color: color-mix(in srgb, var(--av-cat-tool) 32%, transparent);
    background: color-mix(in srgb, var(--av-cat-tool) 10%, transparent);
  }

  .entry-name.cat-other {
    color: var(--av-cat-other);
  }

  .thinking-name {
    font-family: var(--font-sans);
    color: var(--av-thinking-accent);
    border-color: color-mix(in srgb, var(--av-thinking-accent) 32%, transparent);
    background: color-mix(in srgb, var(--av-thinking-accent) 10%, transparent);
  }

  .entry-label {
    font-size: 12.5px;
    color: var(--ink-primary);
    overflow-wrap: anywhere;
    min-width: 0;
  }

  .entry-copy {
    margin-left: auto;
    flex-shrink: 0;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 22px;
    height: 22px;
    border: 1px solid transparent;
    border-radius: 4px;
    background: transparent;
    color: var(--ink-muted);
    cursor: pointer;
  }

  .entry-copy:hover {
    background: var(--surface-hover);
    border-color: var(--border-hairline);
    color: var(--ink-primary);
  }

  .entry-copy.copied {
    color: var(--signal-done);
  }

  .entry-body {
    margin: 0;
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    background: var(--av-code-bg);
    border: 1px solid var(--av-code-border);
    font-family: var(--font-mono);
    font-size: 12px;
    line-height: 1.5;
    color: var(--av-code-text);
    white-space: pre;
    overflow-x: auto;
    max-height: 240px;
    overflow-y: auto;
  }

  .entry-thinking-card {
    border-left: 2px solid var(--av-thinking-accent);
    background: var(--av-thinking-bg);
    border-radius: 0 var(--radius-sm) var(--radius-sm) 0;
    padding: 6px 10px;
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .entry-thinking {
    font-size: 12.5px;
    line-height: 1.55;
    color: var(--ink-secondary);
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }

  @media (max-width: 600px) {
    .log {
      padding: 10px 10px 24px;
    }

    .msg {
      padding: 10px 12px;
    }
  }
</style>
