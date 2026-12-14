<script lang="ts">
  import { tick, untrack } from 'svelte';
  import Icon from './Icon.svelte';
  import { ApiError, fetchTranscript } from '../api';
  import type { TranscriptMessage } from '../types';
  import {
    activitySummary,
    activityToolNames,
    buildTranscriptItems,
    formatTranscriptTime,
    transcriptRoleLabel,
  } from '../utils/transcriptView';

  /**
   * Read-only transcript of a session whose tmux terminal is gone (a ghost node), read from
   * AgentsView through AgentMux. Newest page first; older pages load when scrolled to the top.
   * Text is untrusted and stays plain text (never HTML).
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
  let scroller = $state<HTMLDivElement | undefined>();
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

  function onScroll(): void {
    if (scroller && scroller.scrollTop < LOAD_OLDER_THRESHOLD_PX && !olderError) {
      void loadOlder();
    }
  }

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

  const assistantLabel = $derived(transcriptRoleLabel('assistant', agentType, profileId));
  const roleLabel = (role: string): string =>
    role === 'assistant' ? assistantLabel : transcriptRoleLabel(role, agentType, profileId);
</script>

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
    <div class="log">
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
          <article
            class="msg"
            class:user={item.role === 'user'}
            class:continued={item.continued}
            title={item.continued ? formatTranscriptTime(item.timestamp) : undefined}
          >
            {#if !item.continued}
              <header class="msg-head">
                <span class="who">{roleLabel(item.role)}</span>
                {#if item.timestamp}
                  <time datetime={item.timestamp}>{formatTranscriptTime(item.timestamp)}</time>
                {/if}
              </header>
            {/if}
            {#each item.parts as part, i (i)}
              {#if part.type === 'text'}
                <div class="msg-text">{part.text}</div>
              {:else if part.type === 'code'}
                <pre class="msg-code" data-lang={part.lang || undefined}><code>{part.text}</code></pre>
              {:else}
                <details class="thinking">
                  <summary>思考过程</summary>
                  <div class="thinking-text">{part.text}</div>
                </details>
              {/if}
            {/each}
            {#if item.truncated}
              <p class="cut">内容过长，这里只显示前一部分；完整内容请在 AgentsView 中查看。</p>
            {/if}
          </article>
        {:else}
          <details class="activity">
            <summary>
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
                    <div class="entry-head">
                      <span class="entry-name">{entry.tool}</span>
                      {#if entry.label}
                        <span class="entry-label">{entry.label}</span>
                      {/if}
                    </div>
                    {#if entry.text}
                      <pre class="entry-body">{entry.text}</pre>
                    {/if}
                  {:else}
                    <div class="entry-head">
                      <span class="entry-name thinking-name">思考</span>
                    </div>
                    <div class="entry-thinking">{entry.text}</div>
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

<style>
  .transcript {
    flex: 1;
    min-height: 0;
    overflow-y: auto;
    overscroll-behavior: contain;
    background: var(--surface-canvas);
  }

  .log {
    max-width: 880px;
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
    gap: 6px;
    padding: 10px 14px;
    border-radius: var(--radius-md);
    border: 1px solid var(--border-hairline);
    background: var(--surface-panel);
    min-width: 0;
  }

  .msg.user {
    background: var(--surface-inset);
    border-left: 3px solid var(--accent);
  }

  .msg.continued {
    margin-top: -4px;
  }

  .msg-head {
    display: flex;
    align-items: baseline;
    gap: 8px;
  }

  .who {
    font-size: 12px;
    font-weight: 600;
    color: var(--ink-secondary);
  }

  .msg-head time {
    font-size: 11px;
    color: var(--ink-muted);
  }

  .msg-text {
    font-size: 13.5px;
    line-height: 1.6;
    color: var(--ink-primary);
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }

  .msg-code,
  .entry-body {
    margin: 0;
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    font-family: var(--font-mono);
    font-size: 12px;
    line-height: 1.5;
    color: var(--ink-primary);
    white-space: pre;
    overflow-x: auto;
    max-height: 420px;
    overflow-y: auto;
  }

  .thinking summary,
  .activity summary {
    cursor: pointer;
    font-size: 12px;
    color: var(--ink-muted);
    user-select: none;
  }

  .thinking-text,
  .entry-thinking {
    margin-top: 6px;
    font-size: 12.5px;
    line-height: 1.55;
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
    border: 1px dashed var(--border-strong);
    border-radius: var(--radius-md);
    padding: 6px 12px;
    background: transparent;
  }

  .activity summary {
    display: flex;
    align-items: center;
    gap: 6px;
    min-height: 22px;
    list-style: none;
  }

  .activity summary::-webkit-details-marker {
    display: none;
  }

  .activity-count {
    color: var(--ink-secondary);
    flex-shrink: 0;
  }

  .activity-tools {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    min-width: 0;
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
    align-items: baseline;
    gap: 8px;
    min-width: 0;
  }

  .entry-name {
    flex-shrink: 0;
    font-family: var(--font-mono);
    font-size: 11.5px;
    font-weight: 600;
    color: var(--ink-secondary);
    background: var(--surface-chip);
    border-radius: 4px;
    padding: 1px 6px;
  }

  .thinking-name {
    font-family: var(--font-sans);
  }

  .entry-label {
    font-size: 12.5px;
    color: var(--ink-primary);
    overflow-wrap: anywhere;
  }

  .entry-body {
    max-height: 240px;
  }

  @media (max-width: 600px) {
    .log {
      padding: 10px 10px 24px;
    }

    .msg {
      padding: 9px 11px;
    }
  }
</style>
