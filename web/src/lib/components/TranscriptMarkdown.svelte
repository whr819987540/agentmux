<script lang="ts">
  import TranscriptCodeBlock from './TranscriptCodeBlock.svelte';
  import TranscriptInline from './TranscriptInline.svelte';
  import TranscriptMarkdown from './TranscriptMarkdown.svelte';
  import { parseTranscriptMarkdown, type MdBlock, type MdListItem } from '../utils/transcriptMarkdown';

  let {
    text = '',
    blocks = undefined,
    nested = false,
    tight = false,
    muted = false,
    note = false,
    onToggleTask = undefined,
  }: {
    text?: string;
    blocks?: MdBlock[];
    nested?: boolean;
    tight?: boolean;
    muted?: boolean;
    /** Note reading layout (larger type). */
    note?: boolean;
    /**
     * Makes task checkboxes clickable (notes): called with the item's source-order task
     * index and the requested state. Returns false when the source was not changed: the
     * checkbox then goes back to what the source says.
     */
    onToggleTask?: (taskIndex: number, checked: boolean) => boolean;
  } = $props();

  const resolvedBlocks = $derived(blocks ?? parseTranscriptMarkdown(text));

  function canToggle(item: MdListItem): boolean {
    return Boolean(onToggleTask) && item.taskIndex !== undefined;
  }

  // On `change`, not a cancelled `click`: after a cancelled click the browser puts the
  // checkbox back to its old state, over the one just rendered from the updated source.
  function handleTaskChange(e: Event, item: MdListItem): void {
    if (!onToggleTask || item.taskIndex === undefined) return;
    const box = e.currentTarget as HTMLInputElement;
    if (!onToggleTask(item.taskIndex, box.checked)) box.checked = Boolean(item.checked);
  }
</script>

<div class="markdown" class:nested class:tight class:muted class:note>
  {#each resolvedBlocks as block, i (i)}
    {#if block.type === 'paragraph'}
      <p><TranscriptInline nodes={block.inlines} /></p>
    {:else if block.type === 'heading'}
      {#if block.depth === 1}
        <h1><TranscriptInline nodes={block.inlines} /></h1>
      {:else if block.depth === 2}
        <h2><TranscriptInline nodes={block.inlines} /></h2>
      {:else if block.depth === 3}
        <h3><TranscriptInline nodes={block.inlines} /></h3>
      {:else if block.depth === 4}
        <h4><TranscriptInline nodes={block.inlines} /></h4>
      {:else if block.depth === 5}
        <h5><TranscriptInline nodes={block.inlines} /></h5>
      {:else}
        <h6><TranscriptInline nodes={block.inlines} /></h6>
      {/if}
    {:else if block.type === 'code'}
      <TranscriptCodeBlock text={block.text} lang={block.lang} variant={block.variant} />
    {:else if block.type === 'xml_block'}
      <pre class="unknown-xml-block"><code>{block.text}</code></pre>
    {:else if block.type === 'blockquote'}
      <blockquote>
        <TranscriptMarkdown blocks={block.blocks} nested muted {onToggleTask} />
      </blockquote>
    {:else if block.type === 'list'}
      {#if block.ordered}
        <ol start={block.start !== 1 ? block.start : undefined} class:loose={block.loose}>
          {#each block.items as item, j (j)}
            <li class:task-item={item.task}>
              {#if item.task}
                <input
                  type="checkbox"
                  class="md-task-box"
                  class:interactive={canToggle(item)}
                  disabled={!canToggle(item)}
                  checked={item.checked}
                  aria-label={item.checked ? '已完成' : '未完成'}
                  onchange={(e) => handleTaskChange(e, item)}
                />
                <div class="li-body">
                  <TranscriptMarkdown blocks={item.blocks} nested tight={!item.loose} {onToggleTask} />
                </div>
              {:else}
                <TranscriptMarkdown blocks={item.blocks} nested tight={!item.loose} {onToggleTask} />
              {/if}
            </li>
          {/each}
        </ol>
      {:else}
        <ul class:loose={block.loose}>
          {#each block.items as item, j (j)}
            <li class:task-item={item.task}>
              {#if item.task}
                <input
                  type="checkbox"
                  class="md-task-box"
                  class:interactive={canToggle(item)}
                  disabled={!canToggle(item)}
                  checked={item.checked}
                  aria-label={item.checked ? '已完成' : '未完成'}
                  onchange={(e) => handleTaskChange(e, item)}
                />
                <div class="li-body">
                  <TranscriptMarkdown blocks={item.blocks} nested tight={!item.loose} {onToggleTask} />
                </div>
              {:else}
                <TranscriptMarkdown blocks={item.blocks} nested tight={!item.loose} {onToggleTask} />
              {/if}
            </li>
          {/each}
        </ul>
      {/if}
    {:else if block.type === 'table'}
      <div class="md-table-wrap">
        <table>
          <thead>
            <tr>
              {#each block.header as cell, c (c)}
                <th style:text-align={cell.align || undefined}>
                  <TranscriptInline nodes={cell.inlines} />
                </th>
              {/each}
            </tr>
          </thead>
          {#if block.rows.length > 0}
            <tbody>
              {#each block.rows as row, r (r)}
                <tr>
                  {#each row as cell, c (c)}
                    <td style:text-align={cell.align || undefined}>
                      <TranscriptInline nodes={cell.inlines} />
                    </td>
                  {/each}
                </tr>
              {/each}
            </tbody>
          {/if}
        </table>
      </div>
    {:else if block.type === 'hr'}
      <hr />
    {/if}
  {/each}
</div>

<style>
  .markdown {
    font-size: 13.5px;
    line-height: 1.68;
    color: var(--ink-primary);
    overflow-wrap: anywhere;
    min-width: 0;
  }

  .markdown.note {
    font-size: 14.5px;
    line-height: 1.75;
  }

  .markdown.nested {
    font-size: inherit;
  }

  .markdown.muted {
    color: var(--ink-secondary);
  }

  .markdown.tight > p {
    margin: 0.15em 0;
  }

  .markdown.tight > p:first-child {
    margin-top: 0;
  }

  .markdown.tight > p:last-child {
    margin-bottom: 0;
  }

  .markdown > :first-child {
    margin-top: 0;
  }

  .markdown > :last-child {
    margin-bottom: 0;
  }

  p {
    margin: 0.5em 0;
  }

  h1,
  h2,
  h3,
  h4,
  h5,
  h6 {
    margin: 0.85em 0 0.4em;
    line-height: 1.32;
    font-weight: 600;
    color: var(--ink-primary);
  }

  h1 {
    font-size: 1.32em;
  }

  h2 {
    font-size: 1.18em;
  }

  h3 {
    font-size: 1.08em;
  }

  h4,
  h5,
  h6 {
    font-size: 1em;
  }

  blockquote {
    border-left: 3px solid var(--border-strong);
    margin: 0.55em 0;
    padding: 0.25em 0.95em;
    color: var(--ink-secondary);
  }

  ul,
  ol {
    padding-left: 1.55em;
    margin: 0.45em 0;
  }

  li {
    margin: 0.2em 0;
    line-height: 1.62;
  }

  li.task-item {
    list-style: none;
    display: flex;
    align-items: flex-start;
    gap: 7px;
    margin-left: -1.35em;
  }

  .md-task-box {
    margin-top: 0.32em;
    flex-shrink: 0;
    accent-color: var(--accent);
    pointer-events: none;
  }

  .md-task-box.interactive {
    pointer-events: auto;
    cursor: pointer;
  }

  .li-body {
    flex: 1;
    min-width: 0;
  }

  hr {
    border: none;
    border-top: 1px solid var(--border-hairline);
    margin: 0.8em 0;
  }

  .md-table-wrap {
    overflow-x: auto;
    margin: 0.55em 0;
    max-width: 100%;
  }

  table {
    border-collapse: collapse;
    width: auto;
    max-width: 100%;
    font-size: 12.5px;
    line-height: 1.5;
  }

  th,
  td {
    border: 1px solid var(--border-hairline);
    padding: 6px 10px;
    text-align: left;
    vertical-align: top;
  }

  th {
    background: var(--surface-inset);
    font-weight: 600;
    color: var(--ink-primary);
  }

  .unknown-xml-block {
    margin: 0.55em 0;
    padding: 10px 14px;
    background: var(--surface-inset);
    color: var(--ink-primary);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-md);
    font-family: var(--font-mono);
    font-size: 12px;
    line-height: 1.55;
    white-space: pre-wrap;
    overflow-x: auto;
    max-height: 360px;
    overflow-y: auto;
  }

  .unknown-xml-block code {
    font-family: inherit;
    font-size: inherit;
  }
</style>
