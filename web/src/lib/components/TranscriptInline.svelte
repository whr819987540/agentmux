<script lang="ts">
  import TranscriptInline from './TranscriptInline.svelte';
  import type { MdInline } from '../utils/transcriptMarkdown';

  let { nodes }: { nodes: MdInline[] } = $props();
</script>

{#each nodes as node, i (i)}
  {#if node.type === 'text'}
    {node.text}
  {:else if node.type === 'strong'}
    <strong><TranscriptInline nodes={node.children} /></strong>
  {:else if node.type === 'em'}
    <em><TranscriptInline nodes={node.children} /></em>
  {:else if node.type === 'del'}
    <del><TranscriptInline nodes={node.children} /></del>
  {:else if node.type === 'codespan'}
    <code class="md-inline-code">{node.text}</code>
  {:else if node.type === 'br'}
    <br />
  {:else if node.type === 'link'}
    <a
      href={node.href}
      title={node.title || undefined}
      target="_blank"
      rel="noopener noreferrer"
    >
      <TranscriptInline nodes={node.children} />
    </a>
  {:else if node.type === 'image'}
    {#if node.href}
      <a
        class="md-img-link"
        href={node.href}
        target="_blank"
        rel="noopener noreferrer"
        title={node.href}
      >
        [图片: {node.alt}]
      </a>
    {:else}
      <span class="md-img-pill" title={node.isAsset ? 'AgentsView 本地附件，请在 AgentsView 中查看' : undefined}>
        [图片: {node.alt}]
      </span>
    {/if}
  {/if}
{/each}

<style>
  strong {
    font-weight: 600;
  }

  del {
    opacity: 0.72;
  }

  .md-inline-code {
    font-family: var(--font-mono);
    font-size: 0.86em;
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: 4px;
    padding: 0.1em 0.36em;
    overflow-wrap: anywhere;
  }

  a {
    color: var(--accent);
    text-decoration: none;
    overflow-wrap: anywhere;
  }

  a:hover {
    text-decoration: underline;
  }

  .md-img-link,
  .md-img-pill {
    display: inline-block;
    font-size: 12px;
    padding: 1px 6px;
    border-radius: 4px;
    background: var(--surface-chip);
    border: 1px solid var(--border-hairline);
  }

  .md-img-pill {
    color: var(--ink-secondary);
  }
</style>
