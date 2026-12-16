import { beforeEach, describe, expect, it } from 'vitest';
import {
  clearMarkdownCache,
  parseTranscriptMarkdown,
  safeMarkdownHref,
} from './transcriptMarkdown';

describe('safeMarkdownHref', () => {
  it('allows http, https, and mailto URLs', () => {
    expect(safeMarkdownHref('https://example.com/a?x=1&y=2')).toBe('https://example.com/a?x=1&y=2');
    expect(safeMarkdownHref('http://localhost:8080/docs')).toBe('http://localhost:8080/docs');
    expect(safeMarkdownHref('mailto:dev@example.com')).toBe('mailto:dev@example.com');
  });

  it('rejects javascript, data, file, relative, protocol-relative, and control-obfuscated URLs', () => {
    for (const bad of [
      'javascript:alert(1)',
      'JAVASCRIPT:alert(1)',
      'java\tscript:alert(1)',
      'data:text/html,<script>alert(1)</script>',
      'vbscript:msgbox(1)',
      'file:///etc/passwd',
      '//evil.example/phish',
      '/api/sessions/derive',
      'relative/path',
      '',
      '   ',
    ]) {
      expect(safeMarkdownHref(bad), `expected rejected: ${JSON.stringify(bad)}`).toBeNull();
    }
  });
});

describe('parseTranscriptMarkdown', () => {
  beforeEach(() => {
    clearMarkdownCache();
  });

  it('parses headings, paragraphs, soft line breaks, and inline formatting without double-escaping', () => {
    const blocks = parseTranscriptMarkdown(
      '## Title `a < b`\n\nLine 1\nLine 2 with **bold**, *em*, ~~del~~, `x & y > 0`, and \\*lit\\*.',
    );
    expect(blocks).toEqual([
      {
        type: 'heading',
        depth: 2,
        inlines: [
          { type: 'text', text: 'Title ' },
          { type: 'codespan', text: 'a < b' },
        ],
      },
      {
        type: 'paragraph',
        inlines: [
          { type: 'text', text: 'Line 1' },
          { type: 'br' },
          { type: 'text', text: 'Line 2 with ' },
          { type: 'strong', children: [{ type: 'text', text: 'bold' }] },
          { type: 'text', text: ', ' },
          { type: 'em', children: [{ type: 'text', text: 'em' }] },
          { type: 'text', text: ', ' },
          { type: 'del', children: [{ type: 'text', text: 'del' }] },
          { type: 'text', text: ', ' },
          { type: 'codespan', text: 'x & y > 0' },
          { type: 'text', text: ', and *lit*.' },
        ],
      },
    ]);
  });

  it('parses fenced code blocks including unclosed fences and language info strings', () => {
    const blocks = parseTranscriptMarkdown('Before:\n```typescript title=demo\nconst x = 1 < 2;\n```\n\n```go\nunclosed');
    expect(blocks).toEqual([
      { type: 'paragraph', inlines: [{ type: 'text', text: 'Before:' }] },
      { type: 'code', lang: 'typescript', text: 'const x = 1 < 2;' },
      { type: 'code', lang: 'go', text: 'unclosed' },
    ]);
  });

  it('parses Claude Code bash wrapper tags into code blocks without touching tags inside code fences', () => {
    const src = [
      '<bash-input>git status</bash-input>',
      '<bash-stdout>On branch main</bash-stdout>',
      '<bash-stderr>fatal: error</bash-stderr>',
      '<bash-stdout>   </bash-stdout>',
      '',
      '```xml',
      '<bash-input>literal inside fence</bash-input>',
      '```',
    ].join('\n');

    const blocks = parseTranscriptMarkdown(src);
    expect(blocks).toEqual([
      { type: 'code', lang: 'shell', text: '!git status', variant: 'bash-input' },
      { type: 'code', lang: '', text: 'On branch main', variant: 'bash-stdout' },
      { type: 'code', lang: '', text: 'fatal: error', variant: 'bash-stderr' },
      { type: 'code', lang: 'xml', text: '<bash-input>literal inside fence</bash-input>' },
    ]);
  });

  it('preserves standalone unknown XML blocks as xml_block while keeping HTML tags and inline XML literal', () => {
    const src = [
      '<img src=x onerror="window.__pwned=1"> 修一下',
      '',
      '<system-reminder>',
      'line 1',
      '',
      '```xml',
      '</system-reminder>',
      '```',
      'line 2',
      '</system-reminder>',
      '',
      '<FooBar>inline</FooBar> trailing text',
    ].join('\n');

    const blocks = parseTranscriptMarkdown(src);
    expect(blocks).toHaveLength(3);
    expect(blocks[0]).toEqual({
      type: 'paragraph',
      inlines: [{ type: 'text', text: '<img src=x onerror="window.__pwned=1"> 修一下' }],
    });
    expect(blocks[1]).toEqual({
      type: 'xml_block',
      text: '<system-reminder>\nline 1\n\n```xml\n</system-reminder>\n```\nline 2\n</system-reminder>',
    });
    expect(blocks[2]).toEqual({
      type: 'paragraph',
      inlines: [{ type: 'text', text: '<FooBar>inline</FooBar> trailing text' }],
    });
  });

  it('does not split a paragraph when an unclosed unknown XML tag appears on a later line', () => {
    const blocks = parseTranscriptMarkdown('Intro line\n<unclosed-tag>still same paragraph');
    expect(blocks).toHaveLength(1);
    expect(blocks[0].type).toBe('paragraph');
  });

  it('parses GFM tables with alignment and safe <br> line breaks inside cells', () => {
    const blocks = parseTranscriptMarkdown(
      '| Name | Count |\n|:---|---:|\n| `a.go`<br>line2 | **42** |',
    );
    expect(blocks).toEqual([
      {
        type: 'table',
        header: [
          { align: 'left', inlines: [{ type: 'text', text: 'Name' }] },
          { align: 'right', inlines: [{ type: 'text', text: 'Count' }] },
        ],
        rows: [
          [
            {
              align: 'left',
              inlines: [
                { type: 'codespan', text: 'a.go' },
                { type: 'br' },
                { type: 'text', text: 'line2' },
              ],
            },
            {
              align: 'right',
              inlines: [{ type: 'strong', children: [{ type: 'text', text: '42' }] }],
            },
          ],
        ],
      },
    ]);
  });

  it('parses tight and loose task lists without duplicating checkboxes', () => {
    const blocks = parseTranscriptMarkdown('- [x] done\n\n  details\n\n- [ ] todo');
    expect(blocks).toHaveLength(1);
    const list = blocks[0];
    expect(list.type).toBe('list');
    if (list.type !== 'list') return;
    expect(list.items).toHaveLength(2);
    expect(list.items[0].task).toBe(true);
    expect(list.items[0].checked).toBe(true);
    expect(list.items[0].blocks).toEqual([
      { type: 'paragraph', inlines: [{ type: 'text', text: 'done' }] },
      { type: 'paragraph', inlines: [{ type: 'text', text: 'details' }] },
    ]);
    expect(list.items[1].task).toBe(true);
    expect(list.items[1].checked).toBe(false);
  });

  it('sanitizes unsafe links and turns images into safe non-fetching inline tokens', () => {
    const blocks = parseTranscriptMarkdown(
      '[ok](https://example.com) [bad](javascript:alert(1)) ![shot](https://cdn.example/a.png) ![local](asset://img1.png)',
    );
    expect(blocks).toEqual([
      {
        type: 'paragraph',
        inlines: [
          {
            type: 'link',
            href: 'https://example.com/',
            title: undefined,
            children: [{ type: 'text', text: 'ok' }],
          },
          { type: 'text', text: ' bad ' },
          { type: 'image', alt: 'shot', href: 'https://cdn.example/a.png' },
          { type: 'text', text: ' ' },
          { type: 'image', alt: 'local', isAsset: true },
        ],
      },
    ]);
  });

  it('handles deeply nested blockquotes safely without overflowing the stack', () => {
    const deep = '> '.repeat(60) + 'bottom';
    const blocks = parseTranscriptMarkdown(deep);
    expect(blocks.length).toBeGreaterThan(0);
    expect(JSON.stringify(blocks)).toContain('bottom');
  });

  it('reuses cached AST results for repeated identical input', () => {
    const a = parseTranscriptMarkdown('Hello **world**');
    const b = parseTranscriptMarkdown('Hello **world**');
    expect(b).toBe(a);
  });
});
